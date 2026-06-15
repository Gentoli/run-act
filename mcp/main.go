package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/sirupsen/logrus"
)

var LogThreshold int = 10000
var DefaultPlatform string = "linux/amd64"
var DefaultImage string = "-self-hosted-mount"

func main() {
	// Prevent standard library log and logrus logging from writing to stdout,
	// which would corrupt the MCP stdio transport JSON-RPC stream.
	log.SetOutput(os.Stderr)
	logrus.SetOutput(os.Stderr)

	var toolsDir string
	flag.StringVar(&toolsDir, "tools-dir", "", "Directory containing YAML preconfigured MCP tools")
	flag.IntVar(&LogThreshold, "log-threshold", 10000, "Maximum character length of error log before saving to a file on host")
	flag.StringVar(&DefaultPlatform, "platform", "linux/amd64", "Default Docker platform/container architecture to target (e.g., linux/amd64)")
	flag.Parse()

	if toolsDir == "" {
		homeDir, err := os.UserHomeDir()
		if err == nil {
			toolsDir = filepath.Join(homeDir, ".config", "act-run", "tools")
		} else {
			toolsDir = "tools"
		}
	}

	// Setup the MCP server
	s := server.NewMCPServer(
		"GitHub Actions Runner MCP",
		"1.0.0",
		server.WithToolCapabilities(true),
	)

	// Define the run_action tool schema (original tool)
	runActionTool := mcp.NewTool("run_action",
		mcp.WithDescription("Run a single GitHub Action (local or remote) on a local directory via Docker"),
		mcp.WithString("uses",
			mcp.Required(),
			mcp.Description("The action to run (e.g., 'actions/checkout@v4' or './.github/actions/my-action')"),
		),
		mcp.WithString("workdir",
			mcp.Required(),
			mcp.Description("The absolute path to the workspace directory on the host"),
		),
		mcp.WithObject("with",
			mcp.Description("Optional inputs for the action as a key-value map"),
		),
		mcp.WithObject("env",
			mcp.Description("Optional environment variables for the action as a key-value map"),
		),
		mcp.WithString("platform",
			mcp.Description("Optional runner platform to target (defaults to 'ubuntu-latest')"),
		),
		mcp.WithString("osPlatform",
			mcp.Description("Optional Docker container platform/architecture to target (e.g., 'linux/amd64', 'linux/arm64')."),
		),
		mcp.WithString("image",
			mcp.Description(fmt.Sprintf("Optional Docker image to use for the runner (defaults to '%s' to run directly on the host workspace)", DefaultImage)),
		),
		mcp.WithBoolean("dryrun",
			mcp.Description("Optional dryrun mode to validate action without running it (defaults to false)"),
		),
	)

	// Register original tool
	s.AddTool(runActionTool, handleRunAction)

	// Scan and load preconfigured YAML tools
	_ = os.MkdirAll(toolsDir, 0o755)
	configs, err := loadPreconfiguredTools(toolsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load preconfigured tools from %s: %v\n", toolsDir, err)
	}

	for _, cfg := range configs {
		cfgCopy := cfg // capture loop variable
		if cfgCopy.Passthrough {
			homeDir, err := os.UserHomeDir()
			if err != nil {
				homeDir = "."
			}
			cacheDir := filepath.Join(homeDir, ".cache", "act")
			_ = os.MkdirAll(cacheDir, 0o755)

			token := os.Getenv("GITHUB_TOKEN")
			actionModel, err := resolveActionMetadata(context.Background(), cfgCopy.Uses, cacheDir, token)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Warning: Failed to fetch and parse action.yml metadata for %s: %v\n", cfgCopy.Uses, err)
			} else {
				if cfgCopy.Description == "" && actionModel.Description != "" {
					cfgCopy.Description = actionModel.Description
				}
				for name, actionInput := range actionModel.Inputs {
					if override, ok := cfgCopy.Inputs[name]; ok {
						if override.Description != "" {
							actionInput.Description = override.Description
						}
						if override.Required == nil {
							req := actionInput.Required
							override.Required = &req
						}
						if override.Default == nil && actionInput.Default != "" {
							override.Default = actionInput.Default
						}
						if override.Type == "" {
							override.Type = "string"
						}
						cfgCopy.Inputs[name] = override
					} else {
						req := actionInput.Required
						var defVal any
						if actionInput.Default != "" {
							defVal = actionInput.Default
						}
						cfgCopy.Inputs[name] = ToolInput{
							Type:        "string",
							Description: actionInput.Description,
							Required:    &req,
							Default:     defVal,
						}
					}
				}
			}
		}

		// Ensure 'workdir' is registered on every tool as required
		reqWorkdir := true
		cfgCopy.Inputs["workdir"] = ToolInput{
			Type:        "string",
			Description: "The absolute path to the workspace directory on the host.",
			Required:    &reqWorkdir,
		}

		// Ensure 'osPlatform' is registered on every tool as optional
		reqOsPlatform := false
		cfgCopy.Inputs["osPlatform"] = ToolInput{
			Type:        "string",
			Description: "Optional Docker container platform/architecture to target (e.g. linux/amd64, linux/arm64).",
			Required:    &reqOsPlatform,
		}

		if cfgCopy.Description == "" {
			cfgCopy.Description = fmt.Sprintf("Run GitHub Action %s on the host or container runner.", cfgCopy.Uses)
		}

		// Build and register the dynamically resolved tool
		tool := buildMcpTool(cfgCopy)
		s.AddTool(tool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return handleDynamicAction(ctx, request, cfgCopy)
		})
	}

	// Serve the MCP protocol over Stdio
	if err := server.ServeStdio(s); err != nil {
		fmt.Fprintf(os.Stderr, "MCP server encountered fatal error: %v\n", err)
		os.Exit(1)
	}
}

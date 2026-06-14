package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/nektos/act/pkg/common"
	"github.com/nektos/act/pkg/model"
	"github.com/nektos/act/pkg/runner"
	"github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"
)

type mcpJobLoggerFactory struct {
	logger *logrus.Logger
}

func (f *mcpJobLoggerFactory) WithJobLogger() *logrus.Logger {
	return f.logger
}

func handleDynamicAction(ctx context.Context, request mcp.CallToolRequest, cfg ToolConfig) (*mcp.CallToolResult, error) {
	args := request.GetArguments()

	osPlatform := DefaultPlatform
	if osp, ok := args["osPlatform"].(string); ok && osp != "" {
		osPlatform = osp
	}

	workdir, err := request.RequireString("workdir")
	if err != nil {
		return mcp.NewToolResultError("missing required parameter: workdir"), nil
	}

	dryrun := false
	if d, ok := args["dryrun"].(bool); ok {
		dryrun = d
	}

	// Buffer to capture log outputs
	buf := new(bytes.Buffer)
	multiWriter := io.MultiWriter(buf, os.Stderr)

	jobLogger := logrus.New()
	jobLogger.SetOutput(multiWriter)
	jobLogger.SetLevel(logrus.InfoLevel)
	jobLogger.SetFormatter(&logrus.JSONFormatter{})

	oldLogrusOut := logrus.StandardLogger().Out
	logrus.SetOutput(multiWriter)
	defer func() {
		logrus.SetOutput(oldLogrusOut)
	}()

	oldLogOut := log.Writer()
	log.SetOutput(multiWriter)
	defer func() {
		log.SetOutput(oldLogOut)
	}()

	// Build the inputs map to pass to act
	inputsMap := make(map[string]string)
	for name, input := range cfg.Inputs {
		if name == "workdir" {
			continue
		}
		val, ok := args[name]
		if ok && val != nil {
			inputsMap[name] = fmt.Sprintf("%v", val)
		} else if input.Default != nil {
			inputsMap[name] = fmt.Sprintf("%v", input.Default)
		}
	}

	// Populate step's With and Env blocks
	withMap := make(map[string]string)
	envMap := make(map[string]string)

	if cfg.Passthrough {
		for name, input := range cfg.Inputs {
			if name == "workdir" {
				continue
			}
			if input.Env {
				envMap[name] = fmt.Sprintf("${{ inputs.%s }}", name)
			} else {
				withMap[name] = fmt.Sprintf("${{ inputs.%s }}", name)
			}
		}
	} else {
		for k, v := range cfg.With {
			withMap[k] = v
		}
		for k, v := range cfg.Env {
			envMap[k] = v
		}
		for name, input := range cfg.Inputs {
			if name == "workdir" {
				continue
			}
			if input.Env {
				if _, exists := envMap[name]; !exists {
					envMap[name] = fmt.Sprintf("${{ inputs.%s }}", name)
				}
			}
		}
	}

	// Construct dynamic yaml.Node for the environment map
	var envNode yaml.Node
	if len(envMap) > 0 {
		yamlBytes, err := yaml.Marshal(envMap)
		if err == nil {
			_ = yaml.Unmarshal(yamlBytes, &envNode)
		}
	}

	// Synthesize the in-memory Job, Workflow, and Plan
	job := &model.Job{
		Name: "mcp-job",
		RawRunsOn: yaml.Node{
			Kind:  yaml.ScalarNode,
			Value: cfg.Platform,
		},
		Steps: []*model.Step{
			{
				ID:   "mcp-step",
				Uses: cfg.Uses,
				With: withMap,
				Env:  envNode,
			},
		},
	}

	workflow := &model.Workflow{
		File: "mcp-workflow.yml",
		Name: "mcp-workflow",
		Jobs: map[string]*model.Job{
			"mcp-job": job,
		},
	}

	plan := &model.Plan{
		Stages: []*model.Stage{
			{
				Runs: []*model.Run{
					{
						Workflow: workflow,
						JobID:    "mcp-job",
					},
				},
			},
		},
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = "."
	}
	cacheDir := filepath.Join(homeDir, ".cache", "act")
	_ = os.MkdirAll(cacheDir, 0o755)

	// Initialize runner config
	config := &runner.Config{
		Actor:                 "nektos/act",
		Workdir:               workdir,
		BindWorkdir:           true,
		LogOutput:             true,
		JSONLogger:            true,
		EventName:             "workflow_dispatch", // Native workflow_dispatch support
		Inputs:                inputsMap,           // Directly passed dynamic arguments
		GitHubInstance:        "github.com",
		Platforms:             map[string]string{cfg.Platform: cfg.Image},
		ActionCacheDir:        cacheDir,
		ActionOfflineMode:     false,
		ForcePull:             !dryrun,
		AutoRemove:            true,
		ContainerArchitecture: osPlatform,
	}

	// Handle GITHUB_TOKEN Injection if use_host_github_token is true
	if cfg.UseHostGithubToken {
		token := os.Getenv("GITHUB_TOKEN")
		if token != "" {
			config.Secrets = map[string]string{
				"GITHUB_TOKEN": token,
			}
		}
	}

	config.ActionCache = &runner.GoGitActionCache{
		Path: config.ActionCacheDir,
	}

	// Create runner instance
	r, err := runner.New(config)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to initialize act runner: %v", err)), nil
	}

	runCtx := common.WithDryrun(ctx, dryrun)
	runCtx = runner.WithJobLoggerFactory(runCtx, &mcpJobLoggerFactory{logger: jobLogger})

	executor := r.NewPlanExecutor(plan)
	err = executor(runCtx)

	output := buf.String()
	if err != nil {
		return handleExecutionFailure(err, output, cacheDir)
	}

	// Parse JSON lines to extract raw_output
	var rawOutputBuilder strings.Builder
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry struct {
			Msg       string `json:"msg"`
			RawOutput bool   `json:"raw_output"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err == nil {
			if entry.RawOutput {
				rawOutputBuilder.WriteString(entry.Msg)
			}
		}
	}

	rawOutput := strings.TrimSpace(rawOutputBuilder.String())
	if rawOutput == "" {
		rawOutput = output
	}

	return mcp.NewToolResultText(fmt.Sprintf("Action executed successfully!\n\nAction Output:\n%s", rawOutput)), nil
}

func handleRunAction(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	uses, err := request.RequireString("uses")
	if err != nil {
		return mcp.NewToolResultError("missing required parameter: uses"), nil
	}

	workdir, err := request.RequireString("workdir")
	if err != nil {
		return mcp.NewToolResultError("missing required parameter: workdir"), nil
	}

	// Extract optional parameters
	args := request.GetArguments()

	var withMap map[string]string
	if withObj, ok := args["with"]; ok && withObj != nil {
		if m, ok := withObj.(map[string]any); ok {
			withMap = make(map[string]string)
			for k, v := range m {
				withMap[k] = fmt.Sprintf("%v", v)
			}
		}
	}

	var envMap map[string]string
	if envObj, ok := args["env"]; ok && envObj != nil {
		if m, ok := envObj.(map[string]any); ok {
			envMap = make(map[string]string)
			for k, v := range m {
				envMap[k] = fmt.Sprintf("%v", v)
			}
		}
	}

	platform := "ubuntu-latest"
	if p, ok := args["platform"].(string); ok && p != "" {
		platform = p
	}

	image := "-self-hosted"
	if img, ok := args["image"].(string); ok && img != "" {
		image = img
	}

	dryrun := false
	if d, ok := args["dryrun"].(bool); ok {
		dryrun = d
	}

	osPlatform := DefaultPlatform
	if osp, ok := args["osPlatform"].(string); ok && osp != "" {
		osPlatform = osp
	}

	// Buffer to capture all log outputs (job log, global logrus, standard log)
	buf := new(bytes.Buffer)

	// Setup custom loggers to write to our buffer and stderr simultaneously
	multiWriter := io.MultiWriter(buf, os.Stderr)

	jobLogger := logrus.New()
	jobLogger.SetOutput(multiWriter)
	jobLogger.SetLevel(logrus.InfoLevel)
	jobLogger.SetFormatter(&logrus.JSONFormatter{})

	// Redirect global loggers during execution to capture setup logs
	oldLogrusOut := logrus.StandardLogger().Out
	logrus.SetOutput(multiWriter)
	defer func() {
		logrus.SetOutput(oldLogrusOut)
	}()

	oldLogOut := log.Writer()
	log.SetOutput(multiWriter)
	defer func() {
		log.SetOutput(oldLogOut)
	}()

	// Construct dynamic yaml.Node for the environment map
	var envNode yaml.Node
	if len(envMap) > 0 {
		yamlBytes, err := yaml.Marshal(envMap)
		if err == nil {
			_ = yaml.Unmarshal(yamlBytes, &envNode)
		}
	}

	// Synthesize the in-memory Job, Workflow, and Plan
	job := &model.Job{
		Name: "mcp-job",
		RawRunsOn: yaml.Node{
			Kind:  yaml.ScalarNode,
			Value: platform,
		},
		Steps: []*model.Step{
			{
				ID:   "mcp-step",
				Uses: uses,
				With: withMap,
				Env:  envNode,
			},
		},
	}

	workflow := &model.Workflow{
		File: "mcp-workflow.yml",
		Name: "mcp-workflow",
		Jobs: map[string]*model.Job{
			"mcp-job": job,
		},
	}

	plan := &model.Plan{
		Stages: []*model.Stage{
			{
				Runs: []*model.Run{
					{
						Workflow: workflow,
						JobID:    "mcp-job",
					},
				},
			},
		},
	}

	// Set up cache directories
	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = "."
	}
	cacheDir := filepath.Join(homeDir, ".cache", "act")
	_ = os.MkdirAll(cacheDir, 0o755)

	// Initialize runner config
	config := &runner.Config{
		Actor:                 "nektos/act",
		Workdir:               workdir,
		BindWorkdir:           true, // Critical: preserves host filesystem updates
		LogOutput:             true,
		JSONLogger:            true,
		EventName:             "push",
		GitHubInstance:        "github.com", // Default instance to resolve action download host
		Platforms:             map[string]string{platform: image},
		ActionCacheDir:        cacheDir,
		ActionOfflineMode:     false,
		ForcePull:             !dryrun, // Avoid pulling images during dryrun
		AutoRemove:            true,    // Automatically clean up container on completion/failure
		ContainerArchitecture: osPlatform,
	}

	// Configure the modern Go Git cache
	config.ActionCache = &runner.GoGitActionCache{
		Path: config.ActionCacheDir,
	}

	// Create runner instance
	r, err := runner.New(config)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to initialize act runner: %v", err)), nil
	}

	// Apply dryrun on context if enabled
	runCtx := common.WithDryrun(ctx, dryrun)

	// Inject the custom Step/Job Logger Factory into the execution context
	runCtx = runner.WithJobLoggerFactory(runCtx, &mcpJobLoggerFactory{logger: jobLogger})

	// Get Executor and run
	executor := r.NewPlanExecutor(plan)
	err = executor(runCtx)

	output := buf.String()
	if err != nil {
		return handleExecutionFailure(err, output, cacheDir)
	}

	// Parse JSON lines to extract raw_output
	var rawOutputBuilder strings.Builder
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry struct {
			Msg       string `json:"msg"`
			RawOutput bool   `json:"raw_output"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err == nil {
			if entry.RawOutput {
				rawOutputBuilder.WriteString(entry.Msg)
			}
		}
	}

	rawOutput := strings.TrimSpace(rawOutputBuilder.String())
	if rawOutput == "" {
		// Fallback to full output if no raw output found
		rawOutput = output
	}

	return mcp.NewToolResultText(fmt.Sprintf("Action executed successfully!\n\nAction Output:\n%s", rawOutput)), nil
}

func handleExecutionFailure(err error, output string, cacheDir string) (*mcp.CallToolResult, error) {
	if len(output) <= LogThreshold {
		errorMsg := fmt.Sprintf("Action execution failed with error: %v\n\nExecution Logs:\n%s", err, output)
		return mcp.NewToolResultError(errorMsg), nil
	}

	logsDir := filepath.Join(cacheDir, "logs")
	_ = os.MkdirAll(logsDir, 0o755)
	logFilename := fmt.Sprintf("mcp-run-%s.log", time.Now().Format("20060102-150405.000"))
	logFilePath := filepath.Join(logsDir, logFilename)
	_ = os.WriteFile(logFilePath, []byte(output), 0o644)

	// Extract the last 40 lines of the output as a preview
	lines := strings.Split(output, "\n")
	var preview string
	if len(lines) <= 40 {
		preview = output
	} else {
		preview = strings.Join(lines[len(lines)-40:], "\n")
	}

	errorMsg := fmt.Sprintf(
		"Action execution failed with error: %v\n\n"+
			"--- [LAST 40 LINES OF LOGS AS A PREVIEW] ---\n"+
			"%s\n"+
			"-------------------------------------------\n\n"+
			"The full un-truncated log has been saved to the host filesystem at:\n"+
			"file://%s\n\n"+
			"Tip: If the preview is too short or doesn't show the root cause, you can view the full log file using your file viewing tools.",
		err, preview, logFilePath,
	)

	return mcp.NewToolResultError(errorMsg), nil
}

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
)

func TestHandleRunAction_DryRun(t *testing.T) {
	// Create temporary working directory for test
	tempDir, err := os.MkdirTemp("", "act-mcp-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// Create a dummy action inside the temp directory
	actionYmlContent := `
name: 'Test Action'
description: 'A dummy action for testing'
runs:
  using: 'node20'
  main: 'index.js'
`
	err = os.WriteFile(filepath.Join(tempDir, "action.yml"), []byte(actionYmlContent), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(tempDir, "index.js"), []byte("console.log('hello world');"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	// Prepare MCP call tool request
	req := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "run_action",
			Arguments: map[string]any{
				"uses":    "./", // Run the local action
				"workdir": tempDir,
				"dryrun":  true, // Enable dry-run mode to bypass container startup in unit tests
			},
		},
	}

	// Call the handler
	ctx := context.Background()
	result, err := handleRunAction(ctx, req)

	// Assertions
	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.False(t, result.IsError)
	assert.Len(t, result.Content, 1)

	textResult, ok := result.Content[0].(mcp.TextContent)
	assert.True(t, ok)
	assert.Contains(t, textResult.Text, "Action executed successfully!")
}

func TestLoadPreconfiguredTools(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "act-tools-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	yamlContent := `
name: test_tool
uses: actions/checkout@v4
platform: ubuntu-latest
image: -self-hosted
description: "A tool description"
use_host_github_token: true
inputs:
  my_input:
    type: string
    description: "An input"
    required: true
with:
  input_val: "${{ inputs.my_input }}"
`
	err = os.WriteFile(filepath.Join(tempDir, "test_tool.yaml"), []byte(yamlContent), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	configs, err := loadPreconfiguredTools(tempDir)
	assert.NoError(t, err)
	assert.Len(t, configs, 1)
	assert.Equal(t, "test_tool", configs[0].Name)
	assert.Equal(t, "actions/checkout@v4", configs[0].Uses)
	assert.Equal(t, "ubuntu-latest", configs[0].Platform)
	assert.Equal(t, "-self-hosted", configs[0].Image)
	assert.Equal(t, "A tool description", configs[0].Description)
	assert.True(t, configs[0].UseHostGithubToken)
	assert.Contains(t, configs[0].Inputs, "my_input")
	assert.Equal(t, "string", configs[0].Inputs["my_input"].Type)
	assert.Equal(t, "An input", configs[0].Inputs["my_input"].Description)
	assert.True(t, *configs[0].Inputs["my_input"].Required)
	assert.Equal(t, "${{ inputs.my_input }}", configs[0].With["input_val"])
}

func TestHandleDynamicAction_DryRun(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "act-mcp-dyn-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	actionYmlContent := `
name: 'Test Action'
description: 'A dummy action for testing'
runs:
  using: 'node20'
  main: 'index.js'
`
	err = os.WriteFile(filepath.Join(tempDir, "action.yml"), []byte(actionYmlContent), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(tempDir, "index.js"), []byte("console.log('hello world');"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	cfg := ToolConfig{
		Name:     "test_tool",
		Uses:     "./",
		Platform: "ubuntu-latest",
		Image:    "-self-hosted",
		Inputs: map[string]ToolInput{
			"my_input": {
				Type:        "string",
				Description: "some description",
			},
		},
		With: map[string]string{
			"some_val": "${{ inputs.my_input }}",
		},
	}

	req := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "test_tool",
			Arguments: map[string]any{
				"workdir":  tempDir,
				"my_input": "hello_from_mcp",
				"dryrun":   true,
			},
		},
	}

	ctx := context.Background()
	result, err := handleDynamicAction(ctx, req, cfg)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.False(t, result.IsError)
	assert.Len(t, result.Content, 1)

	textResult, ok := result.Content[0].(mcp.TextContent)
	assert.True(t, ok)
	assert.Contains(t, textResult.Text, "Action executed successfully!")
}

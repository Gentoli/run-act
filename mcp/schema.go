package main

import (
	"github.com/mark3labs/mcp-go/mcp"
)

func buildMcpTool(action ToolConfig) mcp.Tool {
	var opts []mcp.ToolOption
	opts = append(opts, mcp.WithDescription(action.Description))

	for name, input := range action.Inputs {
		var fieldOpts []mcp.PropertyOption
		if input.Description != "" {
			fieldOpts = append(fieldOpts, mcp.Description(input.Description))
		}
		// Required by default
		if input.Required == nil || *input.Required {
			fieldOpts = append(fieldOpts, mcp.Required())
		}
		if input.Default != nil {
			fieldOpts = append(fieldOpts, withDefault(input.Default))
		}

		switch input.Type {
		case "boolean":
			opts = append(opts, mcp.WithBoolean(name, fieldOpts...))
		case "number":
			opts = append(opts, mcp.WithNumber(name, fieldOpts...))
		default:
			opts = append(opts, mcp.WithString(name, fieldOpts...))
		}
	}

	return mcp.NewTool(action.Name, opts...)
}

func withDefault(val any) mcp.PropertyOption {
	return func(p map[string]any) {
		p["default"] = val
	}
}

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/7ar-chat/harness/ai"
	"github.com/7ar-chat/harness/core/work"
	"github.com/7ar-chat/harness/engine/tools"
)

// ActorFunc says who a run's tool calls act as. ok false offers no work tools to that run (for example a thread that
// is not the person's assistant).
type ActorFunc func(ctx context.Context, rc tools.RunContext) (actor work.Actor, ok bool)

// AssistantActor acts as the run's user, from the assistant's channel: ChannelAssistant, recorded as the assistant.
func AssistantActor(_ context.Context, rc tools.RunContext) (work.Actor, bool) {
	if rc.Login == "" {
		return work.Actor{}, false
	}
	return work.Actor{Login: rc.Login, Channel: work.ChannelAssistant, Assistant: true}, true
}

// HarnessTools exposes the same tools as the MCP server to an in-process agent (the built-in assistant): same names,
// same descriptions, same argument schemas, same results. A failed call (IsError) is returned as the tool's error, so
// the agent loop reports it to the model as a failure.
func HarnessTools(d Deps, actor ActorFunc) tools.Provider {
	if actor == nil {
		actor = AssistantActor
	}
	return harnessProvider{d: d, actor: actor}
}

type harnessProvider struct {
	d     Deps
	actor ActorFunc
}

func (harnessProvider) Name() string { return "work" }

func (p harnessProvider) Tools(ctx context.Context, rc tools.RunContext) ([]ai.BaseTool, func(), error) {
	a, ok := p.actor(ctx, rc)
	if !ok {
		return nil, func() {}, nil
	}
	out := make([]ai.BaseTool, 0, len(Tools()))
	for _, t := range Tools() {
		info, err := toolInfo(t)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, harnessTool{info: info, d: p.d, actor: a})
	}
	return out, func() {}, nil
}

// toolInfo is t as the harness describes a tool to the model.
func toolInfo(t *Tool) (*ai.ToolInfo, error) {
	b, err := json.Marshal(t.Input)
	if err != nil {
		return nil, err
	}
	var params map[string]any
	if err := json.Unmarshal(b, &params); err != nil {
		return nil, err
	}
	return &ai.ToolInfo{Name: t.Name, Desc: t.Description, Parameters: params}, nil
}

type harnessTool struct {
	info  *ai.ToolInfo
	d     Deps
	actor work.Actor
}

func (t harnessTool) Info(context.Context) (*ai.ToolInfo, error) { return t.info, nil }

func (t harnessTool) InvokableRun(ctx context.Context, arguments string) (string, error) {
	res := Call(ctx, t.d, t.actor, t.info.Name, json.RawMessage(arguments))
	if res.IsError {
		return "", errors.New(res.Text)
	}
	return res.Text, nil
}

var _ ai.InvokableTool = harnessTool{}

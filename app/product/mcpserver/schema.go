package mcpserver

import "github.com/google/jsonschema-go/jsonschema"

// Small builders for the tools' input schemas: every object is closed (no extra properties), so a model that invents
// an argument is told at once instead of having it ignored.

func object(required []string, props map[string]*jsonschema.Schema) *jsonschema.Schema {
	if required == nil {
		required = []string{}
	}
	return &jsonschema.Schema{Type: "object", Properties: props, Required: required, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}}
}

func str(desc string, maxLen int) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Description: desc, MaxLength: &maxLen}
}

func nonEmpty(desc string, maxLen int) *jsonschema.Schema {
	s := str(desc, maxLen)
	one := 1
	s.MinLength = &one
	return s
}

func enum[T ~string](desc string, vals ...T) *jsonschema.Schema {
	e := make([]any, len(vals))
	for i, v := range vals {
		e[i] = string(v)
	}
	return &jsonschema.Schema{Type: "string", Description: desc, Enum: e}
}

func list(desc string, items *jsonschema.Schema, maxItems int) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "array", Description: desc, Items: items, MaxItems: &maxItems, UniqueItems: true}
}

func boolean(desc string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "boolean", Description: desc}
}

func integer(desc string, lo, hi float64) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "integer", Description: desc, Minimum: &lo, Maximum: &hi}
}

func number(desc string, lo, hi float64) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "number", Description: desc, ExclusiveMinimum: &lo, Maximum: &hi}
}

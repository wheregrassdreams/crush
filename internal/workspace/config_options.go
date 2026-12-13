package workspace

import "context"

// ConfigOptionValue is one selectable value of an agent-advertised
// configuration option, such as a model.
type ConfigOptionValue struct {
	// Value is the protocol identifier the agent expects back in
	// session/set_config_option.
	Value string
	// Label is the human-readable name to render.
	Label string
	// Description is optional supporting text for the value.
	Description string
}

// ConfigOptionGroup is one labelled group of values inside a configuration
// option. Agents use groups to separate providers or plan tiers.
type ConfigOptionGroup struct {
	Name   string
	Values []ConfigOptionValue
}

// ConfigOption mirrors one entry of session/new's configOptions, refreshed
// by config_option_update. Values is set for ungrouped options, Groups for
// grouped ones.
type ConfigOption struct {
	// ID is the protocol identifier, e.g. "model", "mode" or "thinking".
	ID string
	// Name is the human-readable label of the option itself.
	Name string
	// Description is optional supporting text for the option.
	Description string
	// Category is the agent's semantic hint: "model", "mode",
	// "thought_level", or empty when unknown.
	Category string
	// Boolean reports a boolean on/off option. Values and Groups are empty
	// for those.
	Boolean bool
	// Current is the selected value identifier; "true" or "false" for a
	// boolean option.
	Current string
	// Values holds the choices of an ungrouped select option.
	Values []ConfigOptionValue
	// Groups holds the choices of a grouped select option.
	Groups []ConfigOptionGroup
}

// CurrentValue returns the value identified by Current, including its label
// and description, or a synthetic entry carrying the raw identifier when the
// agent did not advertise it.
func (o ConfigOption) CurrentValue() ConfigOptionValue {
	for _, v := range o.Values {
		if v.Value == o.Current {
			return v
		}
	}
	for _, g := range o.Groups {
		for _, v := range g.Values {
			if v.Value == o.Current {
				return v
			}
		}
	}
	if o.Current == "" {
		return ConfigOptionValue{}
	}
	return ConfigOptionValue{Value: o.Current, Label: o.Current}
}

// ConfigHost is the optional capability for agents that advertise session
// configuration options. Callers type-assert once and fall back to a plain
// message when the workspace does not implement it; there are no stubs.
type ConfigHost interface {
	// ConfigOptions returns the options the agent advertised for the
	// session the UI is viewing, in advertisement order.
	ConfigOptions() []ConfigOption
	// SetConfigOption asks the agent to switch one option and folds the
	// response back into the cached option set.
	SetConfigOption(ctx context.Context, optionID, valueID string) error
}

// AuthMethod is one authentication method the agent advertised during
// initialize.
type AuthMethod struct {
	ID          string
	Name        string
	Description string
	// Terminal reports a method the client cannot run through authenticate:
	// the user has to run the agent in an interactive terminal instead.
	Terminal bool
}

// AuthHost is the optional capability for agents that advertise
// authentication methods. Authenticate runs the method agent-side; it may
// block for minutes while the agent completes a browser or device flow.
type AuthHost interface {
	// AuthMethods returns the methods the agent advertised, in
	// advertisement order. It is empty when the agent needs no auth.
	AuthMethods() []AuthMethod
	// Authenticate runs one advertised method. methodID must be an ID from
	// AuthMethods and must not name a terminal method.
	Authenticate(ctx context.Context, methodID string) error
}

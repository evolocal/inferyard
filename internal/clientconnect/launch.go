package clientconnect

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type ClientLaunchSpec struct {
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	UnsetEnv    []string          `json:"unset_env,omitempty"`
	Interactive bool              `json:"interactive,omitempty"`
}

func validateLaunchSpec(clientID string, spec *ClientLaunchSpec) error {
	if spec == nil {
		return nil
	}
	for _, k := range slices.Sorted(maps.Keys(spec.Env)) {
		if !envKeyPattern.MatchString(k) {
			return fmt.Errorf("client spec %q: invalid launch.env key %q", clientID, k)
		}
	}
	for _, k := range spec.UnsetEnv {
		if !envKeyPattern.MatchString(k) {
			return fmt.Errorf("client spec %q: invalid launch.unset_env key %q", clientID, k)
		}
	}
	return nil
}

func cloneLaunchSpec(spec *ClientLaunchSpec) *ClientLaunchSpec {
	if spec == nil {
		return nil
	}
	cloned := *spec
	cloned.Args = slices.Clone(spec.Args)
	cloned.Env = maps.Clone(spec.Env)
	cloned.UnsetEnv = slices.Clone(spec.UnsetEnv)
	return &cloned
}

var _ Launcher = (*DeclarativeConnector)(nil)

func (c *DeclarativeConnector) PrepareLaunch(_ context.Context, gw GatewayInfo, opts LaunchOptions) (LaunchPlan, error) {
	if c == nil {
		return LaunchPlan{}, errors.New("clientconnect: nil declarative connector")
	}
	if c.spec.Launch == nil {
		return LaunchPlan{}, fmt.Errorf("clientconnect: %s does not support direct launch", c.spec.ID)
	}
	lookPath := c.deps.lookPath
	if lookPath == nil {
		lookPath = resolveClientBinary
	}
	binPath, err := lookPath(c.spec.Detect.Binary)
	if err != nil || strings.TrimSpace(binPath) == "" {
		return LaunchPlan{}, fmt.Errorf("clientconnect: %s CLI (%s) not found on PATH", c.spec.DisplayName, c.spec.Detect.Binary)
	}

	cfgPath := c.resolvedConfigPath()
	effGW := WithModel(gw, opts.Model)
	vars := buildTemplateVars(effGW, cfgPath)

	var args []string
	if total := len(c.spec.Launch.Args) + len(opts.ExtraArgs); total > 0 {
		args = make([]string, 0, total)
		for _, a := range c.spec.Launch.Args {
			args = append(args, renderTemplate(a, vars, false))
		}
		args = append(args, opts.ExtraArgs...)
	}

	var env map[string]string
	if len(c.spec.Launch.Env) > 0 {
		env = make(map[string]string, len(c.spec.Launch.Env))
		for k, v := range c.spec.Launch.Env {
			env[k] = renderTemplate(v, vars, false)
		}
	}

	return LaunchPlan{
		ClientID:    c.spec.ID,
		DisplayName: c.spec.DisplayName,
		Binary:      strings.TrimSpace(binPath),
		Args:        args,
		Env:         env,
		UnsetEnv:    slices.Clone(c.spec.Launch.UnsetEnv),
		WorkDir:     strings.TrimSpace(opts.WorkDir),
		Interactive: c.spec.Launch.Interactive,
		Terminal:    NormalizeTerminalID(opts.Terminal),
		ConfigPath:  cfgPath,
		Model:       vars.CurrentModel,
		GatewayURL:  vars.GatewayBaseURL,
	}, nil
}

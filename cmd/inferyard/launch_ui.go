package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"inferyard/internal/clientconnect"
)

var errPromptCancelled = errors.New("selection cancelled")

func formatClientStatusLabel(st clientconnect.ClientStatus) string {
	switch st.Phase {
	case clientconnect.PhaseReady:
		return "ready"
	case clientconnect.PhaseNeedsConnect:
		return "installed (unconfigured)"
	case clientconnect.PhaseNeedsUpdate:
		return "needs update"
	case clientconnect.PhaseNoModel:
		return "no model"
	case clientconnect.PhaseGatewayDown:
		if st.Configured {
			return "configured (gateway offline)"
		}
		return "installed (gateway offline)"
	case clientconnect.PhaseMissing:
		return "not installed"
	case clientconnect.PhaseDisabled:
		return "disabled"
	case clientconnect.PhaseNeedsSignIn:
		return "needs sign-in"
	case clientconnect.PhaseNotRunning:
		return "not running"
	case clientconnect.PhaseModelsOutdated:
		return "models outdated"
	default:
		return cmp.Or(string(st.Phase), "unknown")
	}
}

func formatAgentReasonLabel(reason string) string {
	switch strings.TrimSpace(reason) {
	case "tool_calling_disabled":
		return "tool calling disabled"
	case "formal_mode":
		return "formal mode"
	case "engine_unsupported":
		return "engine unsupported"
	case "low_max_tokens":
		return "max tokens too low"
	case "context_too_small":
		return "context < 32K"
	default:
		if r := strings.TrimSpace(reason); r != "" {
			return r
		}
		return "not Agent-ready"
	}
}

func formatRouteAgentTag(ctx int64, agentReady *bool, agentReason string) string {
	ctxStr := ""
	if ctx > 0 {
		ctxStr = fmt.Sprintf("%d", ctx)
		if ctx >= 1024 && ctx%1024 == 0 {
			ctxStr = fmt.Sprintf("%dK", ctx/1024)
		}
	}
	joinTag := func(status string) string {
		if ctxStr == "" {
			return status
		}
		if status == "" {
			return ctxStr
		}
		return fmt.Sprintf("%s, %s", ctxStr, status)
	}
	if agentReady != nil {
		if *agentReady {
			return joinTag("Agent Ready")
		}
		return joinTag("not Agent-ready: " + formatAgentReasonLabel(agentReason))
	}
	if ctx > 0 && ctx < 32768 {
		return joinTag("context < 32K")
	}
	return ctxStr
}

func formatClientListHuman(w io.Writer, resolved resolvedGateway, statuses []clientconnect.ClientStatus) {
	if resolved.Info.Running {
		modelLabel := cmp.Or(strings.TrimSpace(resolved.Info.CurrentModel), clientconnect.DefaultCurrentModel)
		var extras []string
		if tag := formatRouteAgentTag(resolved.Info.ContextWindow, resolved.Info.AgentReady, resolved.Info.AgentReason); tag != "" {
			extras = append(extras, tag)
		}
		if resolved.Source == "discovered" {
			extras = append(extras, "standalone server")
		}
		suffix := ""
		if len(extras) > 0 {
			suffix = ", " + strings.Join(extras, ", ")
		}
		_, _ = fmt.Fprintf(w, "Gateway: %s (model: %s%s)\n\n", resolved.Info.BaseURL, modelLabel, suffix)
	} else {
		_, _ = fmt.Fprintln(w, "Gateway: offline (start a model in InferYard Studio or pass --gateway <url>)")
		_, _ = fmt.Fprintln(w)
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tNAME\tSTATUS\tVERSION\tCOMMAND")
	for _, st := range statuses {
		cmdStr := cmp.Or(strings.TrimSpace(st.LaunchSnippet), clientconnect.FormatLaunchSnippet(st.ClientID, ""))
		ver := cmp.Or(strings.TrimSpace(st.Version), "-")
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			st.ClientID,
			st.DisplayName,
			formatClientStatusLabel(st),
			ver,
			cmdStr,
		)
	}
	_ = tw.Flush()
}

func promptSelectClient(
	reader *bufio.Reader,
	w io.Writer,
	conns []clientconnect.Connector,
	statuses []clientconnect.ClientStatus,
	restoreMode bool,
) (clientconnect.Connector, error) {
	if len(conns) == 0 {
		return nil, errors.New("no client connectors registered")
	}
	header := "Select a client to launch:"
	if restoreMode {
		header = "Select a client to restore:"
	}
	_, _ = fmt.Fprintln(w, header)
	for i, c := range conns {
		meta := c.Meta()
		label := "unknown"
		if i < len(statuses) {
			label = formatClientStatusLabel(statuses[i])
		}
		_, _ = fmt.Fprintf(w, "  %d. %s (%s)  [%s]\n", i+1, meta.DisplayName, meta.ID, label)
	}

	for {
		_, _ = fmt.Fprint(w, "Enter number or client ID: ")
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			return nil, errPromptCancelled
		}
		choice := strings.TrimSpace(line)
		if choice == "" {
			if err != nil {
				return nil, errPromptCancelled
			}
			_, _ = fmt.Fprintln(w, "Please enter a number or client ID.")
			continue
		}
		if n, nErr := strconv.Atoi(choice); nErr == nil && n >= 1 && n <= len(conns) {
			return conns[n-1], nil
		}
		norm := clientconnect.NormalizeID(choice)
		for _, c := range conns {
			m := c.Meta()
			if m.ID == norm || strings.EqualFold(m.DisplayName, choice) {
				return c, nil
			}
		}
		if err != nil {
			return nil, fmt.Errorf("unknown client selection %q", choice)
		}
		_, _ = fmt.Fprintf(w, "Unknown client %q. Enter 1-%d or a client ID.\n", choice, len(conns))
	}
}

func promptSelectModel(reader *bufio.Reader, w io.Writer, gw clientconnect.GatewayInfo) (string, error) {
	defaultModel := cmp.Or(strings.TrimSpace(gw.CurrentModel), clientconnect.DefaultCurrentModel)
	hasCurrentAlias := defaultModel == clientconnect.DefaultCurrentModel

	_, _ = fmt.Fprintf(w, "Select a model (press Enter for %s):\n", defaultModel)
	if hasCurrentAlias {
		_, _ = fmt.Fprintf(w, "  0. %s (active gateway model) [default]\n", clientconnect.DefaultCurrentModel)
	}
	for i, r := range gw.Routes {
		tag := ""
		if ctxTag := formatRouteAgentTag(r.ContextWindow, r.AgentReady, r.AgentReason); ctxTag != "" {
			tag += " [" + ctxTag + "]"
		}
		if r.IsCurrent && hasCurrentAlias {
			tag += " (active)"
		} else if !hasCurrentAlias && r.ModelID == defaultModel {
			tag += " [default]"
		}
		_, _ = fmt.Fprintf(w, "  %d. %s%s\n", i+1, r.ModelID, tag)
	}

	for {
		_, _ = fmt.Fprintf(w, "Enter number or model ID [%s]: ", defaultModel)
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			return "", errPromptCancelled
		}
		choice := strings.TrimSpace(line)
		if choice == "" {
			return defaultModel, nil
		}
		if hasCurrentAlias && (choice == "0" || strings.EqualFold(choice, clientconnect.DefaultCurrentModel)) {
			return clientconnect.DefaultCurrentModel, nil
		}
		if n, nErr := strconv.Atoi(choice); nErr == nil && n >= 1 && n <= len(gw.Routes) {
			return gw.Routes[n-1].ModelID, nil
		}
		for _, r := range gw.Routes {
			if r.ModelID == choice {
				return r.ModelID, nil
			}
		}
		if err != nil {
			return "", fmt.Errorf("unknown model selection %q", choice)
		}
		_, _ = fmt.Fprintf(w, "Unknown model %q. Enter a listed number, model ID, or press Enter for %s.\n", choice, defaultModel)
	}
}

func handleGatewayResolveErr(deps launchDeps, asJSON bool, explicitURL string, err error) int {
	if errors.Is(err, context.Canceled) {
		return emitLaunchCancelled(deps, asJSON)
	}
	msg := err.Error()
	if strings.TrimSpace(explicitURL) != "" {
		msg = fmt.Sprintf("unable to reach gateway at %s: %v", strings.TrimSpace(explicitURL), err)
	}
	return emitLaunchErr(deps, asJSON, exitBlocked, "gateway_unavailable", msg, nil)
}

func emitUnknownClientErr(deps launchDeps, asJSON bool, rawClient string) int {
	conns := deps.listConnectors()
	avail := make([]string, 0, len(conns))
	for _, c := range conns {
		avail = append(avail, c.Meta().ID)
	}
	msg := fmt.Sprintf("unknown client %q", rawClient)
	if len(avail) > 0 {
		msg = fmt.Sprintf("unknown client %q; available clients: %s", rawClient, strings.Join(avail, ", "))
	}
	return emitLaunchErr(deps, asJSON, exitBlocked, "unknown_client", msg, map[string]any{
		"client":            rawClient,
		"available_clients": avail,
	})
}

func emitLaunchUnsupportedErr(deps launchDeps, asJSON bool, conn clientconnect.Connector) int {
	meta := conn.Meta()
	msg := fmt.Sprintf("%s (%s) does not support direct launch", meta.DisplayName, meta.ID)
	if connectorSupportsConfigWrite(conn) {
		msg += fmt.Sprintf("; run \"inferyard launch %s --config\" instead", meta.ID)
	}
	return emitLaunchErr(deps, asJSON, exitBlocked, "launch_unsupported", msg, map[string]any{"client_id": meta.ID})
}

func emitLaunchJSONOK(deps launchDeps, status string, det any) int {
	res := commandResult{
		Command:      "launch",
		Status:       status,
		Completeness: "complete",
		Limitations:  []string{},
		Details:      det,
	}
	if err := writeJSONLine(deps.stdout, res); err != nil {
		_, _ = fmt.Fprintf(deps.stderr, "encode launch result: %v\n", err)
		return exitError
	}
	return exitOK
}

func emitLaunchErr(deps launchDeps, asJSON bool, code int, reason, msg string, extra map[string]any) int {
	status := "error"
	switch code {
	case exitBlocked:
		status = "blocked"
	case exitInterrupted:
		status = "interrupted"
	}
	_, _ = fmt.Fprintf(deps.stderr, "launch: %s\n", msg)
	if !asJSON {
		return code
	}
	det := map[string]any{
		"reason":  reason,
		"message": msg,
	}
	for k, v := range extra {
		det[k] = v
	}
	res := commandResult{
		Command:      "launch",
		Status:       status,
		Completeness: "incomplete",
		Limitations:  []string{reason},
		Details:      det,
	}
	if err := writeJSONLine(deps.stdout, res); err != nil {
		_, _ = fmt.Fprintf(deps.stderr, "encode launch error: %v\n", err)
		return exitError
	}
	return code
}

func emitLaunchCancelled(deps launchDeps, asJSON bool) int {
	return emitLaunchErr(deps, asJSON, exitInterrupted, "cancelled", "cancelled", nil)
}

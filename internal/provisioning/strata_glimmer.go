package provisioning

import (
	"context"
	"time"
)

func ensureStrataOptionalShape(ctx context.Context, pyExec, shape, feedURL, components, terminalPath string, env []string, timeout time.Duration) {
	if pyExec == "" || shape == "" || feedURL == "" || components == "" {
		return
	}
	_, _, _, _ = runManagedCmd(
		ctx,
		[]string{pyExec, "-c", strataEnsureShapePy, shape, feedURL, components},
		terminalPath,
		append(env, "STRATA_COMPONENTS_DIR="+components, "PYTHONPATH="+terminalPath),
		timeout,
		nil,
		nil,
		false,
		true,
	)
}

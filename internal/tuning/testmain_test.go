package tuning

import (
	"os"
	"testing"

	"inferyard/internal/localnode"
)

func TestMain(m *testing.M) {
	localnode.SetDefaultForceEphemeral(true)
	os.Exit(m.Run())
}

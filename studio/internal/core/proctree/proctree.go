// Package proctree re-exports cross-platform process tree, identity, isolation,
// locking, and blocked-environment primitives from internal/supervisor/proctree.
package proctree

import (
	"os"
	"os/exec"

	base "inferyard/internal/supervisor/proctree"
)

type (
	Identity      = base.Identity
	Row           = base.Row
	BoundedOutput = base.BoundedOutput
	Ops           = base.Ops
)

func HasEmbeddedURLCredentials(value string) bool { return base.HasEmbeddedURLCredentials(value) }
func IsBlockedEnv(key, value string) bool         { return base.IsBlockedEnv(key, value) }
func UniquePositivePIDs(pids []int) []int         { return base.UniquePositivePIDs(pids) }
func SignalPID(pid int64, sig os.Signal) error    { return base.SignalPID(pid, sig) }

func Table() ([]Row, error)      { return base.Table() }
func TableFresh() ([]Row, error) { return base.TableFresh() }
func InvalidateTableCache()      { base.InvalidateTableCache() }

func StartTicks(pid int64) (int64, error) { return base.StartTicks(pid) }
func ReadGroup(pid int64) (int64, error)  { return base.ReadGroup(pid) }
func ReadParent(pid int64) (int64, error) { return base.ReadParent(pid) }

func LockFile(f *os.File) error            { return base.LockFile(f) }
func UnlockFile(f *os.File)                { base.UnlockFile(f) }
func IsolateProcess(cmd *exec.Cmd) error   { return base.IsolateProcess(cmd) }
func ConfigureSubprocessGroup(c *exec.Cmd) { base.ConfigureSubprocessGroup(c) }

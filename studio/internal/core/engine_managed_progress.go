package core

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"time"

	"inferyard/internal/provisioning"
)

type installLineSinkCtxKey struct{}

// withInstallLineSink asks installCommandOutput to stream combined output lines to fn.
func withInstallLineSink(ctx context.Context, fn func(string)) context.Context {
	return context.WithValue(ctx, installLineSinkCtxKey{}, fn)
}

func installLineSinkFromContext(ctx context.Context) func(string) {
	fn, _ := ctx.Value(installLineSinkCtxKey{}).(func(string))
	return fn
}

// runCombinedOutput mirrors cmd.CombinedOutput, additionally streaming lines to the context sink.
func runCombinedOutput(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	sink := installLineSinkFromContext(ctx)
	if sink == nil {
		return cmd.CombinedOutput()
	}
	var buf bytes.Buffer
	split := provisioning.NewLineSplitWriters(1, sink)[0]
	w := io.MultiWriter(&buf, split)
	cmd.Stdout, cmd.Stderr = w, w
	err := cmd.Run()
	split.Flush()
	return buf.Bytes(), err
}

const managedInstallerPublishInterval = 250 * time.Millisecond

func (s *Service) setManagedEngineStage(d *downloadEntry, stage string, step int) {
	s.mu.Lock()
	prev := d.Task
	d.Task.Stage, d.Task.Step, d.Task.Percent, d.Task.Detail = stage, ptr(step), nil, nil
	advanceDownloadProgress(&d.Task, prev)
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	s.mu.Unlock()
}

// managedInstallerSink feeds uv pip output into the task's in-phase Percent and Detail.
func (s *Service) managedInstallerSink(d *downloadEntry) func(string) {
	inst := &provisioning.InstallerProgress{}
	var lastPublish time.Time
	return func(line string) {
		u := inst.Feed(line)
		if u.Kind == provisioning.InstallerLineIgnored {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if d.Task.State != "downloading" {
			return
		}
		prev := d.Task
		if u.Percent != nil {
			d.Task.Percent = ptr(*u.Percent)
		}
		if u.Detail != "" {
			d.Task.Detail = ptr(u.Detail)
		}
		advanceDownloadProgress(&d.Task, prev)
		done := u.Percent != nil && *u.Percent >= 100
		if at := time.Now(); done || at.Sub(lastPublish) >= managedInstallerPublishInterval {
			lastPublish = at
			s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
		}
	}
}

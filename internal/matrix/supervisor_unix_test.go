//go:build !windows

package matrix

import (
	"testing"
	"time"
)

func TestWaitProcessGoneImmediateOnExitedCh(t *testing.T) {
	exited := make(chan struct{})
	start := time.Now()
	go func() {
		time.Sleep(2 * time.Millisecond)
		close(exited)
	}()
	if !waitProcessGone(0, 0, exited, 2*time.Second) {
		t.Fatal("waitProcessGone returned false when exitedCh closed")
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("waitProcessGone took %v, expected immediate wake on exitedCh", elapsed)
	}

	never := make(chan struct{})
	if waitProcessGone(0, 0, never, 10*time.Millisecond) {
		t.Fatal("waitProcessGone returned true before channel closed")
	}
}

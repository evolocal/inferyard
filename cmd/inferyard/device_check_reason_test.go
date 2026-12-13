package main

import "testing"

func TestDeviceCheckSplitGGUFIncompleteReasonLabel(t *testing.T) {
	if got := dcReason("split_gguf_incomplete"); got != "分片 GGUF 文件不完整" {
		t.Fatalf("dcReason(split_gguf_incomplete) = %q, want %q", got, "分片 GGUF 文件不完整")
	}
}

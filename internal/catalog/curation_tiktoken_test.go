package catalog

import "testing"

func TestIsCurationModelAssetPathIncludesTiktokenModel(t *testing.T) {
	for _, rel := range []string{"tiktoken.model", "subdir/tiktoken.model", "qwen4.tiktoken", "tokenization_qwen4.py"} {
		if !isCurationModelAssetPath(rel) {
			t.Errorf("isCurationModelAssetPath(%q) = false, want true", rel)
		}
	}
}

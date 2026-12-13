package provisioning

import "testing"

func TestIsModelAssetPathIncludesTiktokenModel(t *testing.T) {
	for _, rel := range []string{"tiktoken.model", "subdir/tiktoken.model", "qwen4.tiktoken", "tokenization_qwen4.py", "encoding_qwen4.py"} {
		if !IsModelAssetPath(rel) {
			t.Errorf("IsModelAssetPath(%q) = false, want true", rel)
		}
	}
}

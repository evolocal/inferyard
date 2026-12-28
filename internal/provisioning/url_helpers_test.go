package provisioning

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestModelURLNormalizationAndHelpers(t *testing.T) {
	rev := strings.Repeat("c", 40)
	for _, tc := range []struct{ u, kind, wantPlat, wantKind, wantRepo, wantRef, wantPath string }{
		{"https://huggingface.co/org/repo/blob/main/m.gguf/", "auto", "huggingface", "gguf", "org/repo", "main", "m.gguf"},
		{"https://hf.co/org/repo/blob/main/m.gguf", "auto", "huggingface", "gguf", "org/repo", "main", "m.gguf"},
		{"https://www.huggingface.co/org/repo/blob/main/m.gguf", "auto", "huggingface", "gguf", "org/repo", "main", "m.gguf"},
		{"https://www.hf-mirror.com/org/repo/blob/main/m.gguf?download=true", "auto", "huggingface", "gguf", "org/repo", "main", "m.gguf"},
		{"https://www.hf.co/org/repo", "auto", "huggingface", "directory", "org/repo", "main", ""},
		{"https://hf.co/org/repo/", "auto", "huggingface", "directory", "org/repo", "main", ""},
		{"https://www.huggingface.co/org/repo", "auto", "huggingface", "directory", "org/repo", "main", ""},
		{"https://www.modelscope.cn/models/org/repo", "auto", "modelscope", "directory", "org/repo", "master", ""},
		{"https://www.modelscope.cn/models/org/repo/", "auto", "modelscope", "directory", "org/repo", "master", ""},
		{"https://modelscope.cn/models/org/repo/", "auto", "modelscope", "directory", "org/repo", "master", ""},
		{"https://modelscope.cn/models/org/repo/summary", "auto", "modelscope", "directory", "org/repo", "master", ""},
		{"https://www.modelscope.cn/models/org/repo/files", "auto", "modelscope", "directory", "org/repo", "master", ""},
		{"https://www.modelscope.cn/models/org/repo/file/view/main/m.gguf", "auto", "modelscope", "gguf", "org/repo", "main", "m.gguf"},
		{"https://www.modelscope.cn/models/org/repo/blob/main/m.gguf", "auto", "modelscope", "gguf", "org/repo", "main", "m.gguf"},
		{"https://modelscope.cn/models/org/repo/resolve/main/m.gguf", "auto", "modelscope", "gguf", "org/repo", "main", "m.gguf"},
		{"https://modelscope.cn/models/org/repo/tree/main/", "auto", "modelscope", "directory", "org/repo", "main", ""},
	} {
		got, err := ParseResolvableSource(tc.u, tc.kind)
		if err != nil || got.Platform != tc.wantPlat || got.Kind != tc.wantKind || got.Repository != tc.wantRepo || got.Ref != tc.wantRef || got.Path != tc.wantPath {
			t.Errorf("ParseResolvableSource(%q)=(%+v,%v) want platform=%s kind=%s repo=%s ref=%s path=%s", tc.u, got, err, tc.wantPlat, tc.wantKind, tc.wantRepo, tc.wantRef, tc.wantPath)
		}
	}

	for _, bad := range []string{
		"https://www.huggingface.co/org/repo/blob/" + rev + "/m.gguf",
		"https://hf.co/org/repo/blob/" + rev + "/m.gguf",
		"https://www.hf-mirror.com/org/repo/blob/" + rev + "/m.gguf",
		"https://www.modelscope.cn/org/repo/blob/" + rev + "/m.gguf",
		"https://huggingface.co/org/repo/blob/" + rev + "/m.gguf?download=true",
	} {
		if _, err := ParseSource(bad); err == nil {
			t.Errorf("ParseSource(%q) expected strict pinned URL rejection", bad)
		}
	}

	pinnedFile, pinnedDir := "https://huggingface.co/org/repo/blob/"+rev+"/m.gguf", "https://modelscope.cn/org/repo/tree/"+rev
	if !IsPinnedModelURL(pinnedFile) || IsPinnedModelURL("https://huggingface.co/org/repo/blob/main/m.gguf") || IsPinnedModelURL("https://huggingface.co/org/repo/blob/"+rev+"/README.md") {
		t.Fatalf("IsPinnedModelURL mismatch for %q", pinnedFile)
	}
	if !IsPinnedDirectoryURL(pinnedDir) || IsPinnedDirectoryURL(pinnedFile) || IsPinnedDirectoryURL("https://modelscope.cn/org/repo/tree/main") {
		t.Fatalf("IsPinnedDirectoryURL mismatch for %q", pinnedDir)
	}
	if PinnedModelRevision(pinnedFile) != rev || PinnedModelRevision(pinnedDir) != rev || PinnedModelRevision("https://huggingface.co/org/repo/blob/"+strings.ToUpper(rev)+"/m.gguf") != rev || PinnedModelRevision("https://huggingface.co/org/repo/blob/main/m.gguf") != "" {
		t.Fatalf("PinnedModelRevision mismatch")
	}
	if !IsResolvableModelURL("https://www.huggingface.co/org/repo/") || !IsResolvableModelURL("https://modelscope.cn/api/v1/models/org/repo/repo?Revision=master&FilePath=a/b.gguf") || IsResolvableModelURL("http://huggingface.co/org/repo") || IsResolvableModelURL("https://example.com/org/repo") {
		t.Fatalf("IsResolvableModelURL mismatch")
	}
	if !IsSupportedModelURL(pinnedFile) || !IsSupportedModelURL("https://hf.co/org/repo") || !IsSupportedModelURL("https://www.modelscope.cn/models/org/repo/files") || IsSupportedModelURL("https://example.com/org/repo") {
		t.Fatalf("IsSupportedModelURL mismatch")
	}

	body := "GGUF-DATA"
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/models/org/repo/revision/main":
			return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
		case "/api/models/org/repo/tree/" + rev:
			return httpResp(r, 200, `[{"type":"file","path":"config.json","size":22},{"type":"file","path":"tokenizer.json","size":2},{"type":"file","path":"model.safetensors","size":7}]`, nil), nil
		case "/org/repo/resolve/" + rev + "/m.gguf", "/api/v1/models/org/repo/repo":
			if r.Method == http.MethodHead {
				return httpResp(r, 200, "", map[string]string{"Content-Length": fmt.Sprint(len(body))}), nil
			}
			return httpResp(r, 200, body, map[string]string{"Content-Length": fmt.Sprint(len(body))}), nil
		}
		return httpResp(r, 404, "missing", nil), nil
	})
	for _, tc := range []struct {
		u, kind, hfEndpoint, wantPinned, wantDownload string
	}{
		{"https://hf.co/org/repo/blob/main/m.gguf/", "auto", "", "https://huggingface.co/org/repo/blob/" + rev + "/m.gguf", "https://huggingface.co/org/repo/resolve/" + rev + "/m.gguf"},
		{"https://www.huggingface.co/org/repo", "directory", "", "https://huggingface.co/org/repo/tree/" + rev, "https://huggingface.co/org/repo/tree/" + rev},
		{"https://www.hf-mirror.com/org/repo/blob/main/m.gguf", "auto", "https://" + HFMirrorHost, "https://huggingface.co/org/repo/blob/" + rev + "/m.gguf", "https://" + HFMirrorHost + "/org/repo/resolve/" + rev + "/m.gguf"},
		{"https://www.modelscope.cn/models/org/repo/blob/" + rev + "/m.gguf", "auto", "", "https://modelscope.cn/org/repo/blob/" + rev + "/m.gguf", "https://modelscope.cn/api/v1/models/org/repo/repo?Revision=" + rev + "&FilePath=m.gguf"},
	} {
		res, err := ResolveModelURLTyped(context.Background(), ModelResolveOptions{URL: tc.u, Kind: tc.kind, HFEndpoint: tc.hfEndpoint, Client: hc})
		if err != nil || res.PinnedURL != tc.wantPinned || res.DownloadURL != tc.wantDownload || res.Revision != rev {
			t.Errorf("ResolveModelURLTyped(%q)=(%+v,%v) want pinned=%q download=%q", tc.u, res, err, tc.wantPinned, tc.wantDownload)
		}
	}
}

func TestModelScopeDirectoryRevisionPrefersHeadOverInitGitattributes(t *testing.T) {
	initRev := "a69e74222fb2fde62f61b6a03dcf3af52cc15dfa"
	headRev := "41f8005b404b6f630cf8b905bd9eee800aff0dbf"
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/v1/models/EvoLocal/tiny-gguf/repo/files" {
			rev := r.URL.Query().Get("Revision")
			if rev == "master" || rev == headRev {
				return httpResp(r, 200, `{"Code":200,"Data":{"LatestCommitter":{"Id":"","ShortId":"41f8005b","CommittedDate":1798090988},"Files":[{"Path":".gitattributes","Revision":"`+initRev+`","CommittedDate":1798090965,"Size":128,"Type":"blob"},{"Path":"tiny-q4km.gguf","Revision":"`+headRev+`","CommittedDate":1798090988,"Size":25664704,"Type":"blob"}]}}`, nil), nil
			}
			return httpResp(r, 200, `{"Code":200,"Data":{"Files":[{"Path":".gitattributes","Revision":"`+initRev+`","CommittedDate":1798090965,"Size":128,"Type":"blob"}]}}`, nil), nil
		}
		return httpResp(r, 404, "missing", nil), nil
	})
	ins, err := InspectModelSource(context.Background(), ModelInspectOptions{
		URL:    "https://modelscope.cn/models/EvoLocal/tiny-gguf",
		Client: hc,
	})
	if err != nil {
		t.Fatalf("InspectModelSource failed: %v", err)
	}
	if ins.Revision != headRev {
		t.Fatalf("revision = %q, want %q", ins.Revision, headRev)
	}
	if len(ins.Variants) != 1 || ins.Variants[0].Filename != "tiny-q4km.gguf" {
		t.Fatalf("unexpected variants = %+v", ins.Variants)
	}
}

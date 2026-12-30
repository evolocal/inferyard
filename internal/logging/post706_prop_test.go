package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func formatSecretKeyVariant(t *rapid.T, stem string) string {
	parts := strings.Split(stem, "_")
	style := rapid.IntRange(0, 4).Draw(t, "key_style")
	prefix := rapid.SampledFrom([]string{"", "aws", "user", "svc", "x"}).Draw(t, "key_pre")
	suffix := rapid.SampledFrom([]string{"", "id", "val", "v2"}).Draw(t, "key_suf")
	var words []string
	if prefix != "" {
		words = append(words, prefix)
	}
	words = append(words, parts...)
	if suffix != "" {
		words = append(words, suffix)
	}
	switch style {
	case 0:
		return strings.Join(words, "_")
	case 1:
		return strings.Join(words, "-")
	case 2:
		var b strings.Builder
		for i, w := range words {
			if i == 0 {
				b.WriteString(w)
			} else {
				b.WriteString(strings.ToUpper(w[:1]) + w[1:])
			}
		}
		return b.String()
	case 3:
		var b strings.Builder
		for _, w := range words {
			b.WriteString(strings.ToUpper(w[:1]) + w[1:])
		}
		return b.String()
	default:
		return strings.ToUpper(strings.Join(words, "_"))
	}
}

func TestPropB85111ExtendedSecretKeyRedaction(t *testing.T) {
	extendedStems := []string{
		"access_key",
		"private_key",
		"auth_key",
		"publishable_key",
		"cookie",
		"jwt",
		"tskey",
	}
	metricQualifiers := []string{
		"count", "rate", "limit", "budget", "window", "max", "min", "prompt", "completion", "output", "input", "cached",
	}

	rapid.Check(t, func(t *rapid.T) {
		stem := rapid.SampledFrom(extendedStems).Draw(t, "stem")
		key := formatSecretKeyVariant(t, stem)
		if !isSecretKey(key) {
			t.Fatalf("isSecretKey(%q) = false, want true (stem=%q)", key, stem)
		}

		secretVal := "RAWSEC_" + rapid.StringMatching(`[A-Za-z0-9]{8,16}`).Draw(t, "secret_val")
		var buf bytes.Buffer
		logger, closer, err := New(Config{
			Component: "prop.sec",
			Level:     slog.LevelDebug,
			Format:    FormatJSON,
			Writer:    &buf,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		defer closer.Close()

		logger.Info("secret_attr_event", key, secretVal)
		logger.WithGroup(key).Info("secret_group_event", "nested_field", secretVal)

		raw := buf.String()
		if strings.Contains(raw, secretVal) {
			t.Fatalf("secret key %q leaked raw value %q in log:\n%s", key, secretVal, raw)
		}
		lines := strings.Split(strings.TrimSpace(raw), "\n")
		if len(lines) != 2 {
			t.Fatalf("expected 2 JSON log lines, got %d: %s", len(lines), raw)
		}
		var attrObj map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &attrObj); err != nil {
			t.Fatalf("unmarshal line 0: %v", err)
		}
		if attrObj[key] != maskedSecretValue {
			t.Fatalf("attr %q = %#v, want %q", key, attrObj[key], maskedSecretValue)
		}
		var grpObj map[string]any
		if err := json.Unmarshal([]byte(lines[1]), &grpObj); err != nil {
			t.Fatalf("unmarshal line 1: %v", err)
		}
		sub, _ := grpObj[key].(map[string]any)
		if sub == nil || sub["nested_field"] != maskedSecretValue {
			t.Fatalf("secret group %q did not mask nested_field: %#v", key, grpObj)
		}

		qual := rapid.SampledFrom(metricQualifiers).Draw(t, "qual")
		metricKey := qual + "_token"
		if rapid.Bool().Draw(t, "swap_qual") {
			metricKey = "token_" + qual
		}
		if isSecretKey(metricKey) {
			t.Fatalf("isSecretKey(%q) falsely masked metric key", metricKey)
		}
	})
}

func TestPropG51ComponentOverrideNoDuplicateJSONKey(t *testing.T) {
	compGen := rapid.StringMatching(`[a-z][a-z0-9._-]{1,12}`)
	groupGen := rapid.StringMatching(`[a-z]{2,8}`).Filter(func(s string) bool {
		return s != "component" && !isSecretKey(s)
	})

	rapid.Check(t, func(t *rapid.T) {
		nComps := rapid.IntRange(1, 5).Draw(t, "n_comps")
		comps := make([]string, nComps)
		for i := range nComps {
			comps[i] = compGen.Draw(t, fmt.Sprintf("comp_%d", i))
		}
		useGroup := rapid.Bool().Draw(t, "use_group")
		grpName := groupGen.Draw(t, "grp")
		recordOverride := rapid.Bool().Draw(t, "rec_override")
		recComp := compGen.Draw(t, "rec_comp")

		var buf bytes.Buffer
		logger, closer, err := New(Config{
			Component: comps[0],
			Level:     slog.LevelDebug,
			Format:    FormatJSON,
			Writer:    &buf,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		defer closer.Close()

		for _, c := range comps[1:] {
			logger = logger.With(slog.String("component", c))
		}
		wantComp := comps[len(comps)-1]
		if useGroup {
			logger = logger.WithGroup(grpName)
			logger.Info("evt", "k", "v")
		} else if recordOverride {
			wantComp = recComp
			logger.Info("evt", "component", recComp, "k", "v")
		} else {
			logger.Info("evt", "k", "v")
		}

		line := strings.TrimSpace(buf.String())
		if count := strings.Count(line, `"component":`); count != 1 {
			t.Fatalf("expected exactly 1 component key, got %d in %s", count, line)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("invalid JSON line %s: %v", line, err)
		}
		if obj["component"] != wantComp {
			t.Fatalf("component = %#v, want %q in %s", obj["component"], wantComp, line)
		}
		if useGroup {
			sub, _ := obj[grpName].(map[string]any)
			if sub == nil || sub["k"] != "v" {
				t.Fatalf("missing grouped payload under %q in %s", grpName, line)
			}
		}
	})
}

func TestPropG51PostRotationAppendAndSensitiveErrorRedaction(t *testing.T) {
	baseDir := t.TempDir()
	var seq atomic.Int64

	rapid.Check(t, func(t *rapid.T) {
		runDir := filepath.Join(baseDir, strconv.FormatInt(seq.Add(1), 10))
		logPath := filepath.Join(runDir, "shared.log")
		maxBytes := rapid.Int64Range(768, 1536).Draw(t, "max_bytes")

		l1, c1, err := New(Config{
			Component:    "rotator",
			Level:        slog.LevelInfo,
			Format:       FormatJSON,
			FilePath:     logPath,
			MaxFileBytes: maxBytes,
		})
		if err != nil {
			t.Fatalf("New l1: %v", err)
		}
		defer c1.Close()

		l2, c2, err := New(Config{
			Component:    "peer",
			Level:        slog.LevelInfo,
			Format:       FormatJSON,
			FilePath:     logPath,
			MaxFileBytes: maxBytes,
		})
		if err != nil {
			t.Fatalf("New l2: %v", err)
		}
		defer c2.Close()

		seedPad := int(maxBytes*3/4) - 80
		if seedPad < 200 {
			seedPad = 200
		}
		rotPad := int(maxBytes/2) - 80
		if rotPad < 150 {
			rotPad = 150
		}
		rotEvent := "rot_ev_" + rapid.StringMatching(`[a-z0-9]{8}`).Draw(t, "rot_ev")
		peerEvent := "peer_ev_" + rapid.StringMatching(`[a-z0-9]{8}`).Draw(t, "peer_ev")
		followEvent := "follow_ev_" + rapid.StringMatching(`[a-z0-9]{8}`).Draw(t, "follow_ev")

		l1.Info("seed", "pad", strings.Repeat("a", seedPad))
		l1.Info(rotEvent, "pad", strings.Repeat("b", rotPad))
		l2.Info(peerEvent, "pad", "p")
		l1.Info(followEvent, "pad", "f")

		curRaw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("ReadFile active log: %v", err)
		}
		curText := string(curRaw)
		for _, wantEv := range []string{rotEvent, peerEvent, followEvent} {
			if !strings.Contains(curText, wantEv) {
				t.Fatalf("post-rotation write clobbered %q; active log:\n%s", wantEv, curText)
			}
		}
		for i, line := range strings.Split(strings.TrimSpace(curText), "\n") {
			var obj map[string]any
			if err := json.Unmarshal([]byte(line), &obj); err != nil {
				t.Fatalf("corrupted JSON line %d after post-rotation peer write: %v\nline=%q\nfull=%s", i, err, line, curText)
			}
		}

		secretTok := "sk-" + rapid.StringMatching(`[A-Za-z0-9_-]{10,18}`).Draw(t, "err_tok")
		bearerSec := "tok" + rapid.StringMatching(`[A-Za-z0-9]{10,16}`).Draw(t, "err_bearer")
		var errBuf bytes.Buffer
		errLogger, errCloser, err := New(Config{
			Component: "err.redact",
			Level:     slog.LevelDebug,
			Format:    FormatJSON,
			Writer:    &errBuf,
		})
		if err != nil {
			t.Fatalf("New errLogger: %v", err)
		}
		defer errCloser.Close()

		sensitiveErr := errors.New("upstream failed: Authorization: Bearer " + bearerSec + " key=" + secretTok)
		errLogger.Error("req_failed", "err", sensitiveErr)
		LogDuration(context.Background(), errLogger, "op_failed")(sensitiveErr)

		errOut := errBuf.String()
		if strings.Contains(errOut, secretTok) || strings.Contains(errOut, bearerSec) {
			t.Fatalf("sensitive error body leaked credentials:\n%s", errOut)
		}
	})
}

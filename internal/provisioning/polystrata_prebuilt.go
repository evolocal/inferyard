package provisioning

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

var (
	psWinEngineBins   = map[string]bool{"strata-poly.exe": true, "strata.exe": true}
	psPosixEngineBins = map[string]bool{"strata-poly": true, "strata": true}
	psPrebuiltExecs   = map[string]bool{
		"strata-poly.exe": true, "strata.exe": true,
		"strata-poly": true, "strata": true,
		"strata-vision": true, "strata-vision.exe": true,
	}
	psMachOCPU   = map[string]uint32{"arm64": 0x0100000C, "x64": 0x01000007}
	psELFMachine = map[string]uint16{"x64": 62, "arm64": 183}
	psPEMachine  = map[string]uint16{"x64": 0x8664, "arm64": 0xAA64}
)

func psAllowedEngineBins(system string) map[string]bool {
	if system == "Windows" {
		return psWinEngineBins
	}
	return psPosixEngineBins
}

// IsCompatiblePolystrataBinary inspects Mach-O, ELF, or PE headers to verify OS/architecture compatibility.
func IsCompatiblePolystrataBinary(binPath, system, arch string) bool {
	f, err := os.Open(binPath)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, rErr := io.ReadFull(f, buf)
	if rErr != nil && rErr != io.EOF && rErr != io.ErrUnexpectedEOF {
		return false
	}
	data := buf[:n]
	switch system {
	case "Darwin":
		want, hasWant := psMachOCPU[arch]
		if len(data) < 8 {
			return false
		}
		if (data[0] == 0xCF && data[1] == 0xFA && data[2] == 0xED && data[3] == 0xFE) ||
			(data[0] == 0xFE && data[1] == 0xED && data[2] == 0xFA && data[3] == 0xCF) {
			var cpu uint32
			if data[0] == 0xCF {
				cpu = binary.LittleEndian.Uint32(data[4:8])
			} else {
				cpu = binary.BigEndian.Uint32(data[4:8])
			}
			return !hasWant || cpu == want
		}
		if data[0] == 0xCA && data[1] == 0xFE && data[2] == 0xBA && (data[3] == 0xBE || data[3] == 0xBF) {
			stride := 20
			if data[3] == 0xBF {
				stride = 32
			}
			nfat := min(int(binary.BigEndian.Uint32(data[4:8])), 16)
			if len(data) < 8+nfat*stride {
				return false
			}
			if !hasWant {
				return true
			}
			for i := 0; i < nfat; i++ {
				if binary.BigEndian.Uint32(data[8+i*stride:12+i*stride]) == want {
					return true
				}
			}
			return false
		}
		return false
	case "Linux":
		if len(data) < 20 || string(data[:4]) != "\x7fELF" {
			return false
		}
		var mach uint16
		switch data[5] {
		case 1:
			mach = binary.LittleEndian.Uint16(data[18:20])
		case 2:
			mach = binary.BigEndian.Uint16(data[18:20])
		default:
			return false
		}
		want, hasWant := psELFMachine[arch]
		return !hasWant || mach == want
	case "Windows":
		if len(data) < 64 || data[0] != 'M' || data[1] != 'Z' {
			return false
		}
		if _, err := f.Seek(int64(binary.LittleEndian.Uint32(data[60:64])), io.SeekStart); err != nil {
			return false
		}
		var hdr [6]byte
		if _, err := io.ReadFull(f, hdr[:]); err != nil || string(hdr[:4]) != "PE\x00\x00" {
			return false
		}
		want, hasWant := psPEMachine[arch]
		return !hasWant || binary.LittleEndian.Uint16(hdr[4:6]) == want
	default:
		return true
	}
}

type psStagedBackup struct {
	targetDir, staging, backup string
	restore                    bool
	backend                    string
}

func (b *psStagedBackup) commit() {
	if b != nil {
		_ = os.RemoveAll(b.staging)
	}
}

func (b *psStagedBackup) rollback() {
	if b == nil {
		return
	}
	if psExistsLstat(b.targetDir) {
		_ = os.RemoveAll(b.targetDir)
	}
	if b.restore && psExistsLstat(b.backup) && !psExistsLstat(b.targetDir) {
		if os.Rename(b.backup, b.targetDir) == nil {
			_ = SyncDirectory(filepath.Dir(b.targetDir))
		}
	}
	if !(b.restore && psExistsLstat(b.backup)) {
		_ = os.RemoveAll(b.staging)
	}
}

func psStageDirBackup(targetDir string) (*psStagedBackup, error) {
	if !psExistsLstat(targetDir) || psIsLinkedPath(targetDir) || !psIsDirPath(targetDir) {
		return nil, nil
	}
	staging, err := os.MkdirTemp(filepath.Dir(targetDir), ".polystrata-backup-")
	if err != nil {
		return nil, NewPrepError("io_error", 4, nil)
	}
	backup := filepath.Join(staging, filepath.Base(targetDir))
	if err := os.Rename(targetDir, backup); err != nil {
		_ = os.RemoveAll(staging)
		return nil, NewPrepError("io_error", 4, nil)
	}
	obj := &psStagedBackup{targetDir: targetDir, staging: staging, backup: backup, restore: true}
	if err := SyncDirectory(filepath.Dir(targetDir)); err != nil {
		obj.rollback()
		return nil, NewPrepError("io_error", 4, nil)
	}
	return obj, nil
}

func psReadJSONMap(p string) map[string]any {
	if !psIsRegularNonSymlink(p) {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil && m != nil {
		return m
	}
	return nil
}

func psInferPrebuiltBackend(extracted, system, reqBackend, archiveName string) string {
	if reqBackend == "metal" || reqBackend == "cuda" || reqBackend == "hip" {
		return reqBackend
	}
	if meta := psReadJSONMap(filepath.Join(extracted, "BUILD.json")); meta != nil {
		if raw, ok := meta["backend"].(string); ok {
			b := strings.ToLower(strings.TrimSpace(raw))
			if b == "metal" || b == "cuda" || b == "hip" {
				return b
			}
			if b == "rocm" {
				return "hip"
			}
		}
		if v, ok := meta["hip"].(bool); ok && v {
			return "hip"
		}
		if v, ok := meta["rocm"].(bool); ok && v {
			return "hip"
		}
		if v, ok := meta["cuda"].(bool); ok && v {
			return "cuda"
		}
	}
	low := strings.ToLower(archiveName)
	if strings.Contains(low, "hip") || strings.Contains(low, "rocm") {
		return "hip"
	}
	if strings.Contains(low, "cuda") || (system == "Windows" && strings.Contains(low, "strata-poly-windows")) {
		return "cuda"
	}
	if system == "Darwin" || strings.Contains(low, "macos") {
		return "metal"
	}
	return ""
}

func psInstallPrebuiltBinary(
	ctx context.Context, outPath, prebuiltSource, expectedSHA, system, arch, reqBackend string,
	timeout time.Duration, proxyOrigin string, client *HTTPClient, emitter *ProgressEmitter,
) (*psStagedBackup, error) {
	remote, localArchive, kind, err := psResolveArchiveSource(prebuiltSource, DefaultPolystrataSourceURL, true)
	if err != nil {
		return nil, err
	}
	parent := outPath
	if termDir := filepath.Join(outPath, "terminal"); psIsDirPath(termDir) && !psIsLinkedPath(termDir) {
		parent = termDir
	}
	targetDir := filepath.Join(parent, "engine-poly")
	if psExistsLstat(targetDir) && (psIsLinkedPath(targetDir) || !psIsDirPath(targetDir)) {
		return nil, NewPrepError("output_exists", 2, nil)
	}
	staging, err := os.MkdirTemp(parent, ".polystrata-prebuilt-")
	if err != nil {
		return nil, diskErr(err)
	}
	keepStaging := false
	defer func() {
		if !keepStaging {
			_ = os.RemoveAll(staging)
		}
	}()
	archivePath, _, _, err := psStageArchiveFile(
		ctx, staging, remote, localArchive, expectedSHA, timeout, proxyOrigin, client, emitter,
		"setup_engine", 3, 4, "downloading prebuilt strata-poly", "extracting prebuilt strata-poly", nil,
	)
	if err != nil {
		return nil, err
	}
	invalidErr := NewPrepError("polystrata_runtime_invalid", 2, FailureDetails("setup_engine", "polystrata_runtime_invalid"))
	allowed := psAllowedEngineBins(system)
	validate := func(files map[string]bool) error {
		for rel := range files {
			if path.Dir(rel) == "." && allowed[strings.ToLower(rel)] {
				return nil
			}
		}
		return invalidErr
	}
	extracted := filepath.Join(staging, "extracted")
	stripFn := func(names []string) string { return psStripSingleRoot(names) }
	if kind == "tar_gz" {
		err = psExtractSafeTar(ctx, archivePath, extracted, stripFn, nil, validate, psPrebuiltExecs)
	} else {
		err = psExtractSafeZip(ctx, archivePath, extracted, stripFn, nil, validate, psPrebuiltExecs)
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(extracted)
	if err != nil {
		return nil, invalidErr
	}
	compat := false
	for _, e := range entries {
		p := filepath.Join(extracted, e.Name())
		if allowed[strings.ToLower(e.Name())] && psIsRegularNonSymlink(p) && IsCompatiblePolystrataBinary(p, system, arch) {
			compat = true
			break
		}
	}
	if !compat {
		return nil, invalidErr
	}
	effBackend := psInferPrebuiltBackend(extracted, system, reqBackend, filepath.Base(archivePath))
	if effBackend != "" {
		meta := psReadJSONMap(filepath.Join(extracted, "BUILD.json"))
		if meta == nil {
			meta = map[string]any{}
		}
		if v, _ := meta["backend"].(string); v == "" {
			meta["backend"] = effBackend
			if raw, mErr := psMarshalIndentedJSON(meta); mErr == nil {
				_ = os.WriteFile(filepath.Join(extracted, "BUILD.json"), raw, 0o644)
			}
		}
	}
	if err := psContextErr(ctx); err != nil {
		return nil, err
	}
	if err := SyncDirectory(extracted); err != nil {
		return nil, diskErr(err)
	}
	backup := filepath.Join(staging, "previous")
	hadPrev := psExistsLstat(targetDir)
	if hadPrev {
		if err := os.Rename(targetDir, backup); err != nil {
			return nil, NewPrepError("io_error", 4, nil)
		}
	}
	if err := os.Rename(extracted, targetDir); err != nil {
		if hadPrev && psExistsLstat(backup) && !psExistsLstat(targetDir) {
			if os.Rename(backup, targetDir) != nil {
				keepStaging = true
			}
		}
		return nil, NewPrepError("io_error", 4, nil)
	}
	pub := &psStagedBackup{targetDir: targetDir, staging: staging, backup: backup, restore: hadPrev, backend: effBackend}
	keepStaging = true
	if err := SyncDirectory(parent); err != nil {
		pub.rollback()
		return nil, NewPrepError("io_error", 4, nil)
	}
	return pub, nil
}

package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"

	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

// FileIdentity mirrors platforms/identity.py:FileIdentity.
type FileIdentity struct {
	Path    string
	SHA256  string
	Size    int64
	Device  uint64
	Inode   uint64
	MtimeNS int64
}

// Unchanged checks whether the file at Path still has identical stat metadata.
func (f FileIdentity) Unchanged() bool {
	info, err := os.Stat(f.Path)
	if err != nil {
		return false
	}
	dev, ino, ok := pathDevIno(f.Path, info)
	if !ok {
		return false
	}
	return dev == f.Device && ino == f.Inode && info.Size() == f.Size && info.ModTime().UnixNano() == f.MtimeNS
}

// HashFile mirrors platforms/identity.py:hash_file with context cancellation,
// regular-file verification, pre/post fstat TOCTOU checks, and optional SHA-256 verification.
func HashFile(ctx context.Context, targetPath string, expected string) (FileIdentity, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return FileIdentity{}, err
		}
	}
	f, err := os.Open(targetPath)
	if err != nil {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	before, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	if !before.Mode().IsRegular() {
		_ = f.Close()
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_not_regular_file"}
	}
	beforeDev, beforeIno, okBefore := fileDevIno(f, before)
	if !okBefore {
		_ = f.Close()
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	h := sha256.New()
	if _, rErr := fileio.CopyHashFile(ctx, h, f, before.Size()); rErr != nil {
		_ = f.Close()
		if ctx != nil && ctx.Err() != nil && errors.Is(rErr, ctx.Err()) {
			return FileIdentity{}, rErr
		}
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	after, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	afterDev, afterIno, okAfter := fileDevIno(f, after)
	_ = f.Close()
	if !okAfter {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	resolved, err := resolvePath(targetPath)
	if err != nil {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	digest := hex.EncodeToString(h.Sum(nil))
	result := FileIdentity{
		Path:    resolved,
		SHA256:  digest,
		Size:    after.Size(),
		Device:  afterDev,
		Inode:   afterIno,
		MtimeNS: after.ModTime().UnixNano(),
	}
	if before.Size() != after.Size() ||
		before.ModTime().UnixNano() != after.ModTime().UnixNano() ||
		beforeDev != afterDev ||
		beforeIno != afterIno ||
		!result.Unchanged() {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_file_changed_during_hash"}
	}
	if expected != "" && digest != expected {
		return FileIdentity{}, &evidence.PreflightError{Code: "identity_hash_mismatch"}
	}
	return result, nil
}

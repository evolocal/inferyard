package cleanup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"inferyard/internal/store"
)

type workspaceOwnerRecord struct {
	PID        int64  `json:"pid"`
	StartTicks int64  `json:"start_ticks"`
	LogFile    string `json:"log_file"`
}

func resolveOwnerLogName(wsDir, rawLogFile string) (string, bool) {
	name := strings.TrimSpace(rawLogFile)
	if name == "" {
		return "", false
	}
	if filepath.Base(name) == name && name != "." && name != ".." {
		return name, true
	}
	logsDir := filepath.Clean(filepath.Join(wsDir, "logs"))
	cleaned := filepath.Clean(name)
	if filepath.IsAbs(cleaned) {
		if filepath.Dir(cleaned) == logsDir {
			return filepath.Base(cleaned), true
		}
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && filepath.Dir(filepath.Clean(resolved)) == logsDir {
			return filepath.Base(resolved), true
		}
		return "", false
	}
	for _, base := range []string{wsDir, logsDir} {
		joined := filepath.Clean(filepath.Join(base, cleaned))
		if filepath.Dir(joined) == logsDir {
			return filepath.Base(joined), true
		}
	}
	return "", false
}

func activeWorkspaceEngineLogs(wsDir string, ticksFn func(int) (int64, error)) (map[string]struct{}, error) {
	active := map[string]struct{}{}
	inspectJSON := func(raw []byte, source string) error {
		var rec workspaceOwnerRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return fmt.Errorf("parse engine owner %s: %w", source, err)
		}
		name, ok := resolveOwnerLogName(wsDir, rec.LogFile)
		if !ok {
			return nil
		}
		if isProcessPossiblyAlive(rec.PID, rec.StartTicks, ticksFn) {
			active[name] = struct{}{}
		}
		return nil
	}
	if err := readWorkspaceDBOwners(wsDir, inspectJSON); err != nil {
		return nil, err
	}
	if err := inspectOwnerFile(filepath.Join(wsDir, "logs", "engine-owner.json"), inspectJSON); err != nil {
		return nil, err
	}
	if err := readOwnerDir(filepath.Join(wsDir, "engine-owners"), inspectJSON); err != nil {
		return nil, err
	}
	return active, nil
}

func readWorkspaceDBOwners(wsDir string, inspectJSON func([]byte, string) error) error {
	if err := validateWorkspaceDBForCleanup(wsDir); err != nil {
		return err
	}
	dbPath := filepath.Join(wsDir, store.WorkspaceDBFileName)
	if _, statErr := os.Lstat(dbPath); errors.Is(statErr, os.ErrNotExist) {
		return nil
	} else if statErr != nil {
		return statErr
	}
	// Open strictly read-only so DryRun and owner inspection never run migrations or write to workspace.db.
	db, err := sql.Open("sqlite", readOnlySQLiteURI(dbPath))
	if err != nil {
		return fmt.Errorf("open workspace.db for active owner check: %w", err)
	}
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	var exists int
	tableErr := db.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'service_owners' LIMIT 1;`).Scan(&exists)
	if errors.Is(tableErr, sql.ErrNoRows) {
		cancel()
		_ = db.Close()
		return nil
	}
	if tableErr != nil {
		cancel()
		_ = db.Close()
		return fmt.Errorf("open workspace.db for active owner check: %w", tableErr)
	}
	rows, lErr := db.QueryContext(ctx, `SELECT service_id, owner_json FROM service_owners ORDER BY is_primary DESC, service_id ASC;`)
	if lErr != nil {
		cancel()
		_ = db.Close()
		return fmt.Errorf("list service owners: %w", lErr)
	}
	var owners []struct {
		serviceID string
		ownerJSON string
	}
	for rows.Next() {
		var serviceID, ownerJSON string
		if err := rows.Scan(&serviceID, &ownerJSON); err != nil {
			_ = rows.Close()
			cancel()
			_ = db.Close()
			return fmt.Errorf("list service owners: %w", err)
		}
		owners = append(owners, struct {
			serviceID string
			ownerJSON string
		}{serviceID: serviceID, ownerJSON: ownerJSON})
	}
	rowsErr := rows.Err()
	_ = rows.Close()
	cancel()
	closeErr := db.Close()
	if rowsErr != nil {
		return fmt.Errorf("list service owners: %w", rowsErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close workspace.db: %w", closeErr)
	}
	for _, row := range owners {
		if err := inspectJSON([]byte(row.ownerJSON), "workspace.db/"+row.serviceID); err != nil {
			return err
		}
	}
	return nil
}

func readOnlySQLiteURI(absPath string) string {
	slash := filepath.ToSlash(absPath)
	var prefix, rest string
	if strings.HasPrefix(slash, "//") {
		trimmed := strings.TrimPrefix(slash, "//")
		host, pathPart, _ := strings.Cut(trimmed, "/")
		prefix = "file://" + host + "/"
		rest = pathPart
	} else if runtime.GOOS == "windows" || (len(slash) >= 2 && slash[1] == ':' && ((slash[0] >= 'A' && slash[0] <= 'Z') || (slash[0] >= 'a' && slash[0] <= 'z'))) {
		prefix = "file:///"
		rest = strings.TrimPrefix(slash, "/")
	} else {
		prefix = "file://"
		rest = slash
	}
	segs := strings.Split(rest, "/")
	for i, seg := range segs {
		if i == 0 && len(seg) == 2 && seg[1] == ':' {
			continue
		}
		segs[i] = url.PathEscape(seg)
	}
	return prefix + strings.Join(segs, "/") + "?mode=ro&_busy_timeout=5000&_pragma=temp_store=FILE&_pragma=mmap_size=0&_pragma=cache_size=-1024&_query_only=on"
}

func inspectOwnerFile(ownerFile string, inspectJSON func([]byte, string) error) error {
	sym, info, err := isSymlink(ownerFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if sym {
		return &BlockedError{
			Code:    "symlink_refused",
			Message: "engine owner file cannot be a symlink",
		}
	}
	if !info.Mode().IsRegular() {
		return &BlockedError{
			Code:    "invalid_input",
			Message: "engine owner file is not a regular file",
		}
	}
	raw, err := os.ReadFile(ownerFile)
	if err != nil {
		return err
	}
	return inspectJSON(raw, filepath.Base(ownerFile))
}

func readOwnerDir(ownersDir string, inspectJSON func([]byte, string) error) error {
	sym, info, err := isSymlink(ownersDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if sym {
		return &BlockedError{
			Code:    "symlink_refused",
			Message: "engine-owners directory cannot be a symlink",
		}
	}
	if !info.IsDir() {
		return &BlockedError{
			Code:    "invalid_input",
			Message: "engine-owners path is not a directory",
		}
	}
	entries, err := os.ReadDir(ownersDir)
	if err != nil {
		return err
	}
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".json") {
			if err := inspectOwnerFile(filepath.Join(ownersDir, ent.Name()), inspectJSON); err != nil {
				return err
			}
		}
	}
	return nil
}

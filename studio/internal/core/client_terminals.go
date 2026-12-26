package core

import (
	"context"
	"strings"

	"inferyard/internal/clientconnect"
)

type ClientTerminalApp = clientconnect.TerminalApp

const studioMetaClientTerminalKey = "ui:client_terminal"

var detectClientTerminalsFn = clientconnect.DetectInstalledTerminals

func (s *Service) DetectClientTerminals() []clientconnect.TerminalApp {
	detect := detectClientTerminalsFn
	if detect == nil {
		detect = clientconnect.DetectInstalledTerminals
	}
	return detect()
}

func (s *Service) PreferredClientTerminal() string {
	if s == nil {
		return ""
	}
	var raw string
	_ = s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		val, ok, err := sdb.queryOneStr(ctx, `SELECT value FROM studio_meta WHERE key = ?;`, studioMetaClientTerminalKey)
		if err != nil || !ok {
			return err
		}
		raw = val
		return nil
	})
	return clientconnect.NormalizeTerminalID(raw)
}

func (s *Service) SavePreferredClientTerminal(terminalID string) {
	if s == nil {
		return
	}
	norm := clientconnect.NormalizeTerminalID(terminalID)
	_ = s.withStudioDB(true, func(ctx context.Context, sdb *studioDB) error {
		return sdb.execWrite(ctx, `INSERT INTO studio_meta (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at;`, studioMetaClientTerminalKey, norm, now())
	})
}

func (s *Service) resolveClientLaunchTerminal(requested string) string {
	if strings.TrimSpace(requested) != "" {
		return clientconnect.NormalizeTerminalID(requested)
	}
	saved := s.PreferredClientTerminal()
	if saved == "" {
		return ""
	}
	for _, term := range s.DetectClientTerminals() {
		if clientconnect.NormalizeTerminalID(term.ID) == saved {
			return saved
		}
	}
	return ""
}

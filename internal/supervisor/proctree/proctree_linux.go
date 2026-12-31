//go:build linux

package proctree

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func parseLinuxProcStatFields(raw []byte) ([]string, error) {
	s := string(raw)
	end := strings.LastIndexByte(s, ')')
	if end < 0 {
		return nil, os.ErrInvalid
	}
	fields := strings.Fields(s[end+1:])
	if len(fields) < 20 {
		return nil, os.ErrInvalid
	}
	return fields, nil
}

func readLinuxProcStatFields(pid int64) ([]string, error) {
	if pid <= 0 {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile("/proc/" + strconv.FormatInt(pid, 10) + "/stat")
	if err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	return parseLinuxProcStatFields(raw)
}

func isLinuxDeadState(state string) bool {
	return state == "Z" || state == "X"
}

func StartTicks(pid int64) (int64, error) {
	if pid <= 0 {
		return 0, os.ErrNotExist
	}
	raw, err := os.ReadFile("/proc/" + strconv.FormatInt(pid, 10) + "/stat")
	if err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return 0, os.ErrNotExist
		}
		return 0, err
	}
	return ParseProcStat(raw)
}

func ParseProcStat(raw []byte) (int64, error) {
	fields, err := parseLinuxProcStatFields(raw)
	if err != nil {
		return 0, err
	}
	if isLinuxDeadState(fields[0]) {
		return 0, os.ErrNotExist
	}
	return strconv.ParseInt(fields[19], 10, 64)
}

func ReadParent(pid int64) (int64, error) {
	fields, err := readLinuxProcStatFields(pid)
	if err != nil {
		return 0, err
	}
	if isLinuxDeadState(fields[0]) {
		return 0, os.ErrNotExist
	}
	actual, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || actual < 0 {
		return 0, os.ErrInvalid
	}
	return actual, nil
}

func ReadGroup(pid int64) (int64, error) {
	fields, err := readLinuxProcStatFields(pid)
	if err != nil {
		return 0, err
	}
	if isLinuxDeadState(fields[0]) {
		return 0, os.ErrNotExist
	}
	actual, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || actual < 0 {
		return 0, os.ErrInvalid
	}
	return actual, nil
}

func tableRaw() ([]Row, error) {
	dir, err := os.Open("/proc")
	if err != nil {
		return nil, err
	}
	names, err := dir.Readdirnames(-1)
	_ = dir.Close()
	if err != nil {
		return nil, err
	}
	rows := make([]Row, 0, len(names))
	for _, name := range names {
		if len(name) == 0 || name[0] < '1' || name[0] > '9' {
			continue
		}
		pid, err := strconv.ParseInt(name, 10, 64)
		if err != nil || pid <= 0 {
			continue
		}
		fields, err := readLinuxProcStatFields(pid)
		if err != nil || isLinuxDeadState(fields[0]) {
			continue
		}
		ppid, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || ppid < 0 {
			continue
		}
		pgrp, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || pgrp < 0 {
			continue
		}
		rows = append(rows, Row{PID: pid, Parent: ppid, Group: pgrp})
	}
	return rows, nil
}

package proctree

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"math"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"inferyard/internal/redaction"
)

func ContextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

type Identity struct {
	PID        int64 `json:"pid"`
	StartTicks int64 `json:"start_ticks"`
}

type Row struct {
	PID    int64
	Parent int64
	Group  int64
}

type BoundedOutput struct{ bytes.Buffer }

func (b *BoundedOutput) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 4<<20 {
		return 0, os.ErrInvalid
	}
	return b.Buffer.Write(p)
}

var (
	blockedLoaderEnv = map[string]bool{
		"DYLD_INSERT_LIBRARIES": true, "DYLD_LIBRARY_PATH": true, "DYLD_FRAMEWORK_PATH": true,
		"LD_PRELOAD": true, "PYTHONINSPECT": true, "PYTHONSTARTUP": true,
	}
	secretEnvPattern    = regexp.MustCompile(`(?:PASSWORD|PASSWD|SECRET|API_?KEY|ACCESS_KEY|PRIVATE_KEY|AUTH_KEY|BEARER|MYSQL_PWD)|(?:^|_)TOKEN(?:$|_)`)
	urlAuthorityPattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://([^\s/?#"]+)`)
)

func HasEmbeddedURLCredentials(value string) bool {
	for _, match := range urlAuthorityPattern.FindAllStringSubmatch(value, -1) {
		if len(match) > 1 && strings.Contains(match[1], "@") {
			return true
		}
	}
	return false
}

func IsBlockedEnv(key, value string) bool {
	upper := strings.ToUpper(key)
	return blockedLoaderEnv[upper] || (secretEnvPattern.MatchString(upper) && strings.TrimSpace(value) != "") || HasEmbeddedURLCredentials(value) || redaction.HasCredentialValue(value)
}

func UniquePositivePIDs(pids []int) []int {
	if len(pids) == 0 {
		return nil
	}
	seen := make(map[int]bool, len(pids))
	out := make([]int, 0, len(pids))
	for _, pid := range pids {
		if pid > 0 && !seen[pid] {
			seen[pid] = true
			out = append(out, pid)
		}
	}
	return out
}

func SignalPID(pid int64, sig os.Signal) error {
	if pid <= 0 || pid > math.MaxInt32 {
		return os.ErrInvalid
	}
	process, err := os.FindProcess(int(pid))
	if err != nil {
		return err
	}
	defer process.Release()
	if runtime.GOOS == "windows" || sig == os.Kill {
		return process.Kill()
	}
	return process.Signal(sig)
}

type Ops struct {
	Table      func() ([]Row, error)
	ReadParent func(int64) (int64, error)
	ReadGroup  func(int64) (int64, error)
	ReadTicks  func(int64) (int64, error)
}

func FreshOps() Ops {
	return Ops{Table: TableFresh}
}

func (o Ops) ticks(pid int64) (int64, error) {
	if o.ReadTicks != nil {
		return o.ReadTicks(pid)
	}
	return StartTicks(pid)
}

func (o Ops) table() ([]Row, error) {
	if o.Table != nil {
		return o.Table()
	}
	return Table()
}

func (o Ops) parent(pid int64) (int64, error) {
	if o.ReadParent != nil {
		return o.ReadParent(pid)
	}
	return ReadParent(pid)
}

func (o Ops) group(pid int64) (int64, error) {
	if o.ReadGroup != nil {
		return o.ReadGroup(pid)
	}
	return ReadGroup(pid)
}

func (o Ops) SameProcess(p Identity) (bool, error) {
	ticks, err := o.ticks(p.PID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || ticks <= 0 {
		return false, cmp.Or(err, os.ErrInvalid)
	}
	return ticks == p.StartTicks, nil
}

func (o Ops) ConfirmParent(child, parent Identity) error {
	actualParent, err := o.parent(child.PID)
	if err != nil {
		return err
	}
	if actualParent != parent.PID {
		return os.ErrInvalid
	}
	for _, p := range []Identity{parent, child} {
		same, err := o.SameProcess(p)
		if err != nil {
			return err
		}
		if !same {
			return os.ErrInvalid
		}
	}
	return nil
}

func (o Ops) ConfirmGroup(p Identity, group int64) error {
	actual, err := o.group(p.PID)
	if err != nil {
		return err
	}
	if actual != group {
		return os.ErrInvalid
	}
	same, err := o.SameProcess(p)
	if err != nil {
		return err
	}
	if !same {
		return os.ErrInvalid
	}
	return nil
}

func (o Ops) DiscoverWorkers(root Identity, processGroup int64, prevWorkers []Identity, allowExitedRootGroup bool) ([]Identity, error) {
	if root.StartTicks <= 0 {
		return nil, os.ErrInvalid
	}
	rows, err := o.table()
	if err != nil {
		return nil, err
	}
	rootTicks, rootErr := o.ticks(root.PID)
	if rootErr != nil && !errors.Is(rootErr, os.ErrNotExist) {
		return nil, rootErr
	}
	rootAlive := rootErr == nil && rootTicks == root.StartTicks
	anchored := rootAlive || (allowExitedRootGroup && processGroup > 0 && errors.Is(rootErr, os.ErrNotExist))
	var known map[int64]int64
	if !anchored {
		known = make(map[int64]int64, len(prevWorkers)+1)
		known[root.PID] = root.StartTicks
		for _, w := range prevWorkers {
			if w.PID == root.PID {
				continue
			}
			known[w.PID] = w.StartTicks
		}
	}

	var parentHead map[int64]int
	var nextChild []int
	var sameGroupIndices []int
	var knownRowPIDs []int64
	if len(rows) > 0 {
		parentHead = make(map[int64]int, len(rows)/8)
		nextChild = make([]int, len(rows))
		for i := len(rows) - 1; i >= 0; i-- {
			row := rows[i]
			if !anchored {
				if _, ok := known[row.PID]; ok {
					knownRowPIDs = append(knownRowPIDs, row.PID)
				}
			}
			if row.PID == root.PID {
				continue
			}
			if processGroup > 0 && row.Group == processGroup {
				sameGroupIndices = append(sameGroupIndices, i)
			}
			if row.Parent > 0 {
				nextChild[i] = parentHead[row.Parent]
				parentHead[row.Parent] = i + 1
			}
		}
		slices.Reverse(sameGroupIndices)
		slices.Reverse(knownRowPIDs)
	}

	if !anchored {
		for _, pid := range knownRowPIDs {
			if ticks, err := o.ticks(pid); err == nil && ticks == known[pid] {
				anchored = true
				break
			}
		}
	}

	var liveWorkers []Identity
	liveKnown := map[int64]int64{root.PID: root.StartTicks}
	liveParents := map[int64]int64{}
	if rootAlive {
		liveParents[root.PID] = root.StartTicks
	}
	for _, w := range prevWorkers {
		if w.PID == root.PID {
			continue
		}
		if expected, exists := liveKnown[w.PID]; exists && expected == w.StartTicks {
			continue
		}
		same, err := o.SameProcess(w)
		if err != nil {
			return nil, err
		}
		if same {
			if _, exists := liveKnown[w.PID]; exists {
				continue
			}
			liveWorkers = append(liveWorkers, w)
			liveKnown[w.PID], liveParents[w.PID] = w.StartTicks, w.StartTicks
		}
	}

	if len(rows) == 0 {
		return liveWorkers, nil
	}

	queued := make([]bool, len(rows))
	queue := make([]int, 0, len(sameGroupIndices)+16)
	enqueue := func(idx int) {
		if !queued[idx] {
			queued[idx] = true
			queue = append(queue, idx)
		}
	}
	enqueueChildren := func(parentPID int64) {
		for cur := parentHead[parentPID]; cur != 0; cur = nextChild[cur-1] {
			enqueue(cur - 1)
		}
	}
	for _, idx := range sameGroupIndices {
		enqueue(idx)
	}
	if rootAlive {
		enqueueChildren(root.PID)
	}
	for _, w := range liveWorkers {
		enqueueChildren(w.PID)
	}

	discoveredNew := false
	for head := 0; head < len(queue); head++ {
		row := rows[queue[head]]
		sameGroup := row.Group > 0 && row.Group == processGroup
		parentTicks, childOfLive := liveParents[row.Parent]
		if !sameGroup && !childOfLive {
			continue
		}
		ticks, err := o.ticks(row.PID)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || ticks <= 0 {
			return nil, os.ErrPermission
		}
		if expected, exists := liveKnown[row.PID]; exists {
			if expected != ticks {
				return nil, os.ErrInvalid
			}
			continue
		}
		minTicks := root.StartTicks
		if !sameGroup && parentTicks > minTicks {
			minTicks = parentTicks
		}
		if !anchored || (sameGroup && rootErr == nil && rootTicks != root.StartTicks) || ticks < minTicks {
			if !sameGroup {
				continue
			}
			return nil, os.ErrInvalid
		}
		if len(liveWorkers) >= 128 {
			return nil, os.ErrInvalid
		}
		identity := Identity{PID: row.PID, StartTicks: ticks}
		var confirmErr error
		if sameGroup {
			confirmErr = o.ConfirmGroup(identity, processGroup)
		} else {
			confirmErr = o.ConfirmParent(identity, Identity{PID: row.Parent, StartTicks: parentTicks})
		}
		if confirmErr != nil {
			if same, checkErr := o.SameProcess(identity); checkErr == nil && !same {
				continue
			}
			if !sameGroup {
				if parentSame, pErr := o.SameProcess(Identity{PID: row.Parent, StartTicks: parentTicks}); pErr == nil && !parentSame {
					continue
				}
			}
			return nil, confirmErr
		}
		liveWorkers = append(liveWorkers, identity)
		liveKnown[identity.PID], liveParents[identity.PID] = identity.StartTicks, identity.StartTicks
		discoveredNew = true
		enqueueChildren(identity.PID)
	}
	if discoveredNew {
		for _, idx := range queue {
			row := rows[idx]
			expected, exists := liveKnown[row.PID]
			if !exists {
				continue
			}
			ticks, err := o.ticks(row.PID)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || ticks <= 0 {
				return nil, os.ErrPermission
			}
			if expected != ticks {
				return nil, os.ErrInvalid
			}
		}
	}
	return liveWorkers, nil
}

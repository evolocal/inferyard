package remotenode

import (
	"context"
	"time"
)

var legacyJobStates = map[string]string{
	"finished":    "done",
	"error":       "failed",
	"blocked":     "failed",
	"interrupted": "failed",
}

func (a *Agent) hasActiveJobs() bool {
	if a.jobs != nil {
		return a.jobs.HasActive()
	}
	return hasActiveJobsOnDiskWithRef(a.dbRef, a.creds.StateDir)
}

// reconcileJobsOnTakeover marks pre-restart running/starting/queued jobs as failed
// once when this agent actually becomes the active node owner (never in NewAgent).
func (a *Agent) reconcileJobsOnTakeover() {
	if a.jobs != nil && a.jobs.isExecBusy() {
		a.jobsReconciled.Store(true)
		return
	}
	if a.jobsReconciled.CompareAndSwap(false, true) {
		reconcileStaleJobsWithRef(a.dbRef, a.creds.StateDir)
	}
}

// reconcileStaleJobsOnDisk transitions any job still marked starting/running/queued
// from before this agent took ownership to failed (agent_restarted) inside remote-agent.db
// (migrating any legacy disk job.json records first).
func reconcileStaleJobsOnDisk(stateDir string) {
	reconcileStaleJobsWithRef(nil, stateDir)
}

func reconcileStaleJobsWithRef(ref *agentDBRef, stateDir string) {
	now := time.Now().UTC().Format(time.RFC3339)
	hasDB := agentDBFileExists(stateDir)
	var legacy []remoteJobRow
	if !hasDB {
		legacy = scanLegacyDiskJobs(stateDir)
		if len(legacy) == 0 {
			return
		}
	}
	_ = withAgentDB(ref, stateDir, true, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		if len(legacy) > 0 {
			_ = db.ImportRemoteJobsIfAbsent(ctx, legacy, kvKeyMigratedJobs)
		} else {
			ensureLegacyJobsMigrated(ctx, db, stateDir)
		}
		_, err := db.ReconcileActiveRemoteJobs(ctx, now)
		return err
	})
}

func normalizedJobState(doc map[string]any) string {
	rawState, _ := doc["state"].(string)
	if rawState == "" {
		rawState, _ = doc["status"].(string)
	}
	if rawState == "" {
		return "failed"
	}
	if mapped, exists := legacyJobStates[rawState]; exists {
		return mapped
	}
	return rawState
}

func isActiveJobState(state string) bool {
	return state == "running" || state == "starting" || state == "queued"
}

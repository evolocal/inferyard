package preflight

import (
	"cmp"
	"fmt"
	"slices"

	"inferyard/internal/catalog"
)

func Evaluate(spec TargetSpec, hw HardwareSnapshot) Verdict {
	mode := cmp.Or(spec.Mode, ModeRun)
	assumedCtx := spec.ContextSize
	if assumedCtx <= 0 {
		assumedCtx = DefaultAssumedContext
	}
	if spec.MaxContext > 0 && assumedCtx > spec.MaxContext {
		assumedCtx = spec.MaxContext
	}
	minCtx := spec.MinContextSize
	if minCtx <= 0 {
		minCtx = min(assumedCtx, DefaultMinContext)
	} else {
		minCtx = min(assumedCtx, minCtx)
	}
	kvFactor := spec.KVFactor
	if kvFactor <= 0 {
		kvFactor = catalog.ExtraArgsKVFactor(spec.EngineFamily, spec.ExtraArgs)
	}

	weightsBytes, kvBytes, estBytes := estimateBreakdown(spec.ModelBytes, assumedCtx, kvFactor, spec.KVArch)
	minDisk := spec.MinDiskBytes
	if minDisk <= 0 && spec.ModelBytes > 0 {
		minDisk = catalog.DefaultMinDiskBytes(spec.ModelBytes)
	}
	diskOK := spec.Installed || hw.Profile.DiskFreeBytes == nil || minDisk <= 0 || *hw.Profile.DiskFreeBytes >= minDisk

	poolCap, hostCap, isDiscreteGPU := resolveHardwareCapBytes(spec, hw.Profile)
	effectiveCap := poolCap
	partialOffload := false
	if isDiscreteGPU && supportsHostOffload(spec) && estBytes > poolCap && hostCap >= estBytes {
		effectiveCap = hostCap
		partialOffload = true
	}

	liveFree := resolveLiveFreeBytes(hw, isDiscreteGPU && !partialOffload)
	availBytes := effectiveCap
	if liveFree != nil && *liveFree >= 0 {
		if effectiveCap > 0 {
			availBytes = min(effectiveCap, *liveFree)
		} else {
			availBytes = *liveFree
		}
	} else if hw.ManagedUsedBytes > 0 && effectiveCap > 0 {
		availBytes = max(int64(0), effectiveCap-hw.ManagedUsedBytes)
	}
	afterReclaim := availBytes
	if hw.ReclaimableBytes > 0 {
		afterReclaim = availBytes + hw.ReclaimableBytes
		if effectiveCap > 0 {
			afterReclaim = min(effectiveCap, afterReclaim)
		}
	}

	bd := Breakdown{
		WeightsBytes:           weightsBytes,
		KVBytes:                kvBytes,
		EstimatedMemBytes:      estBytes,
		AssumedContextSize:     assumedCtx,
		RecommendedContextSize: assumedCtx,
		HardwareCapBytes:       effectiveCap,
		AvailableBytes:         availBytes,
		LiveFreeBytes:          liveFree,
		ManagedUsedBytes:       hw.ManagedUsedBytes,
		ReclaimableBytes:       hw.ReclaimableBytes,
		DiskFreeBytes:          hw.Profile.DiskFreeBytes,
		MinDiskBytes:           minDisk,
		DiskOK:                 diskOK,
	}

	var hardReasons, softReasons, warnReasons []string
	var actions []Action
	var secOverridden, memOverridden bool
	var secSoftBlocked, memSoftBlocked bool

	addReason := func(dst *[]string, code string) {
		if code != "" && !slices.Contains(*dst, code) {
			*dst = append(*dst, code)
		}
	}

	if spec.Security != nil {
		if spec.Security.Blocked() {
			if !spec.Security.CanOverride {
				addReason(&hardReasons, ReasonSecurityBlocked)
			} else if !spec.OverrideUnsafe {
				secSoftBlocked = true
				addReason(&softReasons, ReasonSecurityBlocked)
			} else {
				secOverridden = true
				addReason(&warnReasons, ReasonSecurityOverridden)
			}
		} else if spec.Security.Warned() {
			addReason(&warnReasons, ReasonSecurityWarning)
		}
	}

	if platReason := checkPlatformCompatibility(spec, hw.Profile); platReason != "" {
		addReason(&hardReasons, platReason)
	}

	if !diskOK {
		addReason(&hardReasons, ReasonInsufficientDisk)
		actions = append(actions, buildVariantActions(spec, hw.Profile, assumedCtx, kvFactor, effectiveCap, true)...)
		actions = append(actions, buildRemoteNodeActions(spec, hw, assumedCtx, kvFactor)...)
	}

	if partialOffload {
		addReason(&warnReasons, ReasonPartialOffloadRAM)
	}

	if spec.ModelBytes > 0 && effectiveCap > 0 {
		estAt := func(ctx int64) int64 {
			_, _, tot := estimateBreakdown(spec.ModelBytes, ctx, kvFactor, spec.KVArch)
			return tot
		}
		minEst := estAt(minCtx)
		switch {
		case minEst > effectiveCap:
			if spec.OverrideMemory && len(hardReasons) == 0 && !secSoftBlocked {
				memOverridden = true
				addReason(&warnReasons, ReasonMemoryOverridden)
				addReason(&warnReasons, ReasonInsufficientMemory)
			} else {
				memSoftBlocked = true
				addReason(&softReasons, ReasonInsufficientMemory)
			}
			actions = append(actions, buildVariantActions(spec, hw.Profile, assumedCtx, kvFactor, effectiveCap, false)...)
			actions = append(actions, buildRemoteNodeActions(spec, hw, assumedCtx, kvFactor)...)
			if diskOK && (mode == ModeEval || mode == ModeDownload) {
				actions = append(actions, Action{
					Kind:   ActionDownloadOnly,
					Label:  "Download only",
					Detail: "Download model weights without launching inference on this host",
				})
			}
			if !memOverridden {
				actions = append(actions, Action{
					Kind:   ActionForceOverride,
					Label:  "Force override",
					Detail: "Proceed anyway and mark run with memory_override=true",
				})
			}
		case estBytes > effectiveCap:
			recCtx := findBestFittingContext(assumedCtx, minCtx, effectiveCap, estAt)
			bd.RecommendedContextSize = recCtx
			if spec.OverrideMemory && len(hardReasons) == 0 && !secSoftBlocked {
				memOverridden = true
				addReason(&warnReasons, ReasonMemoryOverridden)
			}
			addReason(&warnReasons, ReasonContextTooLarge)
			actions = append(actions, Action{
				Kind:        ActionLowerContext,
				Label:       fmt.Sprintf("Lower context to %d", recCtx),
				Detail:      fmt.Sprintf("Requested context %d exceeds memory ceiling; %d fits within hardware budget", assumedCtx, recCtx),
				ContextSize: recCtx,
			})
			recEst := estAt(recCtx)
			if recEst > availBytes {
				addReason(&warnReasons, ReasonInsufficientLiveMemory)
				if len(hw.ReclaimableServiceIDs) > 0 && afterReclaim > availBytes {
					actions = append(actions, Action{
						Kind:       ActionStopServices,
						Label:      "Stop running services",
						Detail:     "Release memory held by managed services before launch",
						ServiceIDs: slices.Clone(hw.ReclaimableServiceIDs),
					})
				}
			}
		case estBytes > availBytes:
			addReason(&warnReasons, ReasonInsufficientLiveMemory)
			if len(hw.ReclaimableServiceIDs) > 0 && estBytes <= afterReclaim {
				actions = append(actions, Action{
					Kind:       ActionStopServices,
					Label:      "Stop running services",
					Detail:     "Stop other managed services to free enough live memory",
					ServiceIDs: slices.Clone(hw.ReclaimableServiceIDs),
				})
			} else {
				if len(hw.ReclaimableServiceIDs) > 0 && afterReclaim > availBytes {
					actions = append(actions, Action{
						Kind:       ActionStopServices,
						Label:      "Stop running services",
						Detail:     "Free memory held by managed services",
						ServiceIDs: slices.Clone(hw.ReclaimableServiceIDs),
					})
				}
				targetBudget := max(availBytes, afterReclaim)
				if recCtx := findBestFittingContext(assumedCtx, minCtx, targetBudget, estAt); recCtx < assumedCtx && estAt(recCtx) <= targetBudget {
					bd.RecommendedContextSize = recCtx
					actions = append(actions, Action{
						Kind:        ActionLowerContext,
						Label:       fmt.Sprintf("Lower context to %d", recCtx),
						Detail:      fmt.Sprintf("Reduce context from %d to %d to fit live available memory", assumedCtx, recCtx),
						ContextSize: recCtx,
					})
				} else if minEst < estBytes {
					bd.RecommendedContextSize = minCtx
					actions = append(actions, Action{
						Kind:        ActionLowerContext,
						Label:       fmt.Sprintf("Lower context to %d", minCtx),
						Detail:      fmt.Sprintf("Reduce context from %d to %d to lower memory pressure", assumedCtx, minCtx),
						ContextSize: minCtx,
					})
				}
			}
		case float64(estBytes)/float64(effectiveCap) >= 0.85:
			addReason(&warnReasons, ReasonTightMemory)
			comfortCap := int64(float64(effectiveCap) * 0.80)
			if recCtx := findBestFittingContext(assumedCtx, minCtx, comfortCap, estAt); recCtx < assumedCtx && estAt(recCtx) <= comfortCap {
				bd.RecommendedContextSize = recCtx
				actions = append(actions, Action{
					Kind:        ActionLowerContext,
					Label:       fmt.Sprintf("Lower context to %d", recCtx),
					Detail:      "Reduce context for safer memory headroom",
					ContextSize: recCtx,
				})
			}
		}
	}

	reasons := make([]string, 0, len(hardReasons)+len(softReasons)+len(warnReasons))
	for _, list := range [][]string{hardReasons, softReasons, warnReasons} {
		for _, r := range list {
			if !slices.Contains(reasons, r) {
				reasons = append(reasons, r)
			}
		}
	}

	verdict := Verdict{
		Level:              LevelReady,
		CanOverride:        true,
		MemoryOverridden:   memOverridden,
		SecurityOverridden: secOverridden,
		Reasons:            reasons,
		Breakdown:          bd,
		Actions:            dedupeActions(actions),
	}

	switch {
	case len(hardReasons) > 0:
		verdict.Level = LevelHardBlock
		verdict.CanOverride = false
		verdict.MemoryOverridden = false
		verdict.PrimaryReason = hardReasons[0]
		verdict.Actions = filterOutForceOverride(verdict.Actions)
	case secSoftBlocked:
		verdict.Level = LevelSoftBlock
		verdict.CanOverride = true
		verdict.PrimaryReason = ReasonSecurityBlocked
	case memSoftBlocked:
		verdict.Level = LevelSoftBlock
		verdict.CanOverride = true
		verdict.PrimaryReason = ReasonInsufficientMemory
	case len(warnReasons) > 0:
		verdict.Level = LevelWarn
		verdict.CanOverride = true
		verdict.PrimaryReason = warnReasons[0]
	}

	return verdict
}

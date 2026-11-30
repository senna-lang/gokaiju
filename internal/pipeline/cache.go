package pipeline

import (
	"context"
	"path/filepath"

	"github.com/senna-lang/gokaiju/internal/mutant"
	"github.com/senna-lang/gokaiju/internal/resultcache"
	"github.com/senna-lang/gokaiju/internal/runner"
)

func (r *runState) warnCache() {
	if !r.cacheWarned {
		r.cacheWarned = true
		if r.opts.CacheWarning != nil {
			r.opts.CacheWarning()
		}
	}
}

func (r *runState) cacheEnvironment(active int, plain bool) []string {
	return runner.CacheEnvironment(r.runner.GoRoot, active, plain)
}

func (r *runState) lookup(ctx context.Context, pp *preparedPackage) bool {
	plan := resultcache.Plan(pp.pkg.ModuleDir, pp.plan.Mutants)
	fixed, reason := resultcache.BuildIdentity(ctx, pp.pkg.Dir, pp.pkg.ImportPath, pp.bin.Path, r.opts.Implementation, plan, r.opts.Workers, r.opts.TimeoutCoefficient)
	if reason != "" {
		pp.cacheState.State, pp.cacheState.Reason = "bypass", reason
		return false
	}
	pp.identity = resultcache.Identity{Root: pp.pkg.ModuleDir, Module: pp.pkg.Module, Package: pp.pkg.ImportPath, Fixed: fixed, Plan: plan}
	entry, reason, err := r.cache.Load(pp.identity)
	if err != nil {
		r.warnCache()
	}
	if entry != nil {
		if resultcache.Match(entry.Inputs, r.cacheEnvironment) {
			for i, m := range pp.plan.Mutants {
				m.Status = entry.Statuses[i]
			}
			pp.cacheHit = true
			pp.cacheState.State, pp.cacheState.Reason = "hit", ""
			return true
		}
		reason = "runtime inputs changed"
	}
	pp.cacheState.State, pp.cacheState.Reason = "miss", reason
	pp.inputs = resultcache.NewCollector(pp.pkg.ModuleDir, filepath.Dir(pp.workDir))
	return false
}

// publish runs only after every package and report output have succeeded.
// Resolve all candidates before publishing any, so cancellation during a
// later package's input revalidation cannot publish an earlier package.
func (r *runState) publish(ctx context.Context, packages []*preparedPackage) CacheStats {
	var stats CacheStats
	if r.cache == nil {
		if r.opts.Cache {
			for _, pp := range packages {
				stats.Packages = append(stats.Packages, CachePackage{Package: pp.pkg.ImportPath, State: "bypass", Reason: r.cacheUnavailable})
			}
		}
		return stats
	}
	type pendingEntry struct {
		pp    *preparedPackage
		entry *resultcache.Entry
	}
	var pending []pendingEntry
	for _, pp := range packages {
		if pp.cacheHit || pp.inputs == nil {
			continue
		}
		inputs, reason := pp.inputs.Snapshot()
		statuses := make([]mutant.Status, 0, len(pp.plan.Mutants))
		for _, m := range pp.plan.Mutants {
			statuses = append(statuses, m.Status)
			switch m.Status {
			case mutant.Killed, mutant.Lived, mutant.NotCovered, mutant.NotViable:
			default:
				reason = "incomplete or timed out package result"
			}
		}
		if reason == "" && !resultcache.Match(inputs, r.cacheEnvironment) {
			reason = "runtime inputs changed before storage"
		}
		if reason == "" {
			fixed, why := resultcache.BuildIdentity(ctx, pp.pkg.Dir, pp.pkg.ImportPath, pp.bin.Path, r.opts.Implementation, pp.identity.Plan, r.opts.Workers, r.opts.TimeoutCoefficient)
			if why != "" || fixed != pp.identity.Fixed {
				reason = "build inputs changed before storage"
			}
		}
		if reason != "" {
			pp.cacheState.State, pp.cacheState.Reason = "bypass", reason
			continue
		}
		pending = append(pending, pendingEntry{pp, &resultcache.Entry{Schema: resultcache.Schema, Adapter: resultcache.Adapter, Identity: pp.identity, Inputs: inputs, Statuses: statuses}})
	}
	for _, candidate := range pending {
		if ctx.Err() != nil {
			break
		}
		if !resultcache.Match(candidate.entry.Inputs, r.cacheEnvironment) {
			candidate.pp.cacheState.State, candidate.pp.cacheState.Reason = "bypass", "runtime inputs changed before storage"
			continue
		}
		if err := r.cache.Save(candidate.entry); err != nil {
			r.warnCache()
			candidate.pp.cacheState.State, candidate.pp.cacheState.Reason = "bypass", "storage unavailable"
		}
	}
	for _, pp := range packages {
		if pp.cacheHit {
			stats.Hits++
			stats.Reused += len(pp.plan.Mutants)
		}
		stats.Packages = append(stats.Packages, pp.cacheState)
	}
	return stats
}

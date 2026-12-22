package selection

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/Upstate-run/kamal-autodeploy/internal/config"
	"github.com/Upstate-run/kamal-autodeploy/internal/github"
)

// ErrPreviousAutomaticFailure keeps dependent jobs blocked when a failed attempt is suppressed.
var ErrPreviousAutomaticFailure = errors.New("previous automatic deployment attempt failed")

// GuardAPI is what the deploy job's last check before Kamal needs.
type GuardAPI interface {
	API
	Commit(sha string) (github.CommitMetadata, error)
	Compare(base, head string) (string, error)
	BranchHead(branch string) (string, error)
	CreateDeployment(sha, environment, task string, payload github.DeploymentPayload, description string) (int64, error)
	CreateStatus(id int64, state, logURL, description string) error
}

// GuardResult says whether the deploy job may run Kamal, and the Deployment it opened.
type GuardResult struct {
	Held         bool
	Proceed      bool
	Reason       string
	DeploymentID int64
}

// Guard runs inside the deploy job after the concurrency lock is held, right before Kamal.
// A deploy is stale (and skipped) when another run has meanwhile deployed this commit or a
// newer one, or when the commit is no longer on the branch. It also stops at a held unit
// unless it was requested after the record that holds it. Rollbacks and doctor runs are
// explicit requests and are never skipped as stale. A redeploy or rebuild is explicit too,
// but its commit and CI are checked again here, and it is refused when a newer run has
// changed the unit. For everything except doctor it opens a Deployment with status
// in_progress; Record closes it.
func Guard(api GuardAPI, cfg *config.Config, unit config.Unit, d Decision, runID, logURL string) (GuardResult, error) {
	if d.AutomaticHead != "" && !cfg.Automatic() {
		return GuardResult{}, errors.New("automatic deployment is disabled (activation: manual)")
	}
	if d.Action == ActionDoctor {
		return GuardResult{Proceed: true, Reason: "connectivity check"}, nil
	}
	if d.Action != ActionDeploy && d.Action != ActionRollback && !IsRecovery(d.Action) {
		return GuardResult{Reason: "nothing to do"}, nil
	}
	// A run ID that is not a number (outside Actions) compares as zero.
	run, _ := strconv.ParseInt(runID, 10, 64)
	if IsRecovery(d.Action) {
		if err := recheckRecovery(api, cfg, unit, d, run); err != nil {
			return GuardResult{}, fmt.Errorf("%s refused: %w", d.Action, err)
		}
	}
	if d.Action == ActionDeploy {
		st, err := ReadState(api, unit)
		if err != nil {
			return GuardResult{}, err
		}
		// Automatic work never crosses a hold, and neither does a re-run or an older run.
		if st.Held() && d.Rerun {
			return GuardResult{Held: true, Reason: "a re-run does not deploy a unit held after a rollback, redeploy or rebuild; dispatch action=deploy again"}, nil
		}
		if st.Held() && (d.AutomaticHead != "" || (run > 0 && st.LatestRunID > run)) {
			return GuardResult{Held: true, Reason: "the unit is held after a rollback, redeploy or rebuild; dispatch action=deploy to resume"}, nil
		}
		if st.Baseline != "" && st.Baseline != d.Baseline {
			rel, err := api.Compare(d.SHA, st.Baseline)
			if err != nil {
				return GuardResult{}, err
			}
			if rel == "ahead" || rel == "identical" {
				return GuardResult{Reason: fmt.Sprintf("stale: %s was deployed meanwhile and already contains %s", short(st.Baseline), short(d.SHA))}, nil
			}
		}
		if d.AutomaticHead != "" {
			failed, err := failedAutomaticAttempt(api, unit, d)
			if err != nil {
				return GuardResult{}, err
			}
			if failed {
				reason := fmt.Sprintf("automatic attempt for %s already failed at branch head %s; dispatch action=deploy to retry, or push a new commit", short(d.SHA), short(d.AutomaticHead))
				return GuardResult{Reason: reason}, fmt.Errorf("%w: %s", ErrPreviousAutomaticFailure, reason)
			}
		}
		head, err := api.BranchHead(cfg.Branch)
		if err != nil {
			return GuardResult{}, err
		}
		if d.AutomaticHead != "" {
			hold, err := guardHold(api, head, d.SHA)
			if err != nil {
				return GuardResult{}, err
			}
			if hold != "" {
				return GuardResult{Held: true, Reason: "automatic deployments held by [skip-deploy] at " + short(hold)}, nil
			}
		}
		rel, err := api.Compare(d.SHA, head)
		if err != nil {
			return GuardResult{}, err
		}
		if rel != "ahead" && rel != "identical" {
			return GuardResult{Reason: fmt.Sprintf("stale: %s is no longer on %s (history was rewritten)", short(d.SHA), cfg.Branch)}, nil
		}
	}
	payload := github.DeploymentPayload{Unit: unit.ID, Kind: d.Action, Version: d.Version, RunID: runID, AutomaticHead: d.AutomaticHead}
	desc := "kamal-autodeploy " + d.Action + " " + unit.ID
	id, err := api.CreateDeployment(d.SHA, unit.Environment, config.DeploymentTask, payload, desc)
	if err != nil {
		return GuardResult{}, err
	}
	if err := api.CreateStatus(id, "in_progress", logURL, desc); err != nil {
		return GuardResult{}, err
	}
	return GuardResult{Proceed: true, Reason: d.Reason, DeploymentID: id}, nil
}

// recheckRecovery repeats selection's eligibility rule for a redeploy or rebuild right
// before the change: the commit is on the deploy branch and its required CI passed.
func recheckRecovery(api GuardAPI, cfg *config.Config, unit config.Unit, d Decision, run int64) error {
	if d.AutomaticHead != "" || d.Version != d.SHA {
		return errors.New("only a manual request for one commit is accepted")
	}
	if d.Rerun {
		return errors.New("this is a re-run of an earlier request; dispatch again if you still want this version")
	}
	if len(unit.Requires) == 0 {
		return errors.New("no required CI workflow was given")
	}
	st, err := ReadState(api, unit)
	if err != nil {
		return err
	}
	if run > 0 && st.LatestRunID > run {
		return errors.New("a newer run has changed this unit; dispatch again if you still want this version")
	}
	head, err := api.BranchHead(cfg.Branch)
	if err != nil {
		return err
	}
	rel, err := api.Compare(d.SHA, head)
	if err != nil {
		return err
	}
	if rel != "ahead" && rel != "identical" {
		return fmt.Errorf("%s is not on %s", short(d.SHA), cfg.Branch)
	}
	ci := &ciCache{api: api, in: Input{Config: cfg, Repo: d.Repo}, cache: map[string][]github.WorkflowRun{}}
	v, detail, err := ci.verdict(d.SHA, unit)
	if err != nil {
		return err
	}
	if v != CISuccess {
		return fmt.Errorf("required CI for %s is %s (%s)", short(d.SHA), v, detail)
	}
	return nil
}

// Record closes the Deployment Guard opened. outcome is the deploy step's outcome
// (success, failure, cancelled, skipped). Only success advances the unit's baseline.
func Record(api GuardAPI, id int64, outcome, logURL string) error {
	state := "failure"
	switch outcome {
	case "success":
		state = "success"
	case "cancelled", "skipped":
		state = "error"
	}
	return api.CreateStatus(id, state, logURL, "kamal-autodeploy: "+outcome)
}

// Inspect durable attempt records under the deployment lock. A later branch head
// permits recovery even when path-filtered CI still selects the same older SHA.
// Legacy records and explicit manual attempts do not suppress automatic work.
func failedAutomaticAttempt(api API, unit config.Unit, decision Decision) (bool, error) {
	failed := false
	err := api.WalkDeployments(unit.Environment, config.DeploymentTask, func(d github.Deployment) error {
		if d.Payload.Unit != unit.ID || d.Payload.Kind != ActionDeploy || d.SHA != decision.SHA || d.Payload.AutomaticHead != decision.AutomaticHead {
			return nil
		}
		states, err := api.States(d.ID)
		if err != nil {
			return err
		}
		for _, state := range states {
			if state == "success" {
				return github.ErrStop
			}
		}
		for _, state := range states {
			if state == "failure" || state == "error" {
				failed = true
				return github.ErrStop
			}
		}
		return nil
	})
	// Preserve the existing unknown-history recovery policy when no matching attempt
	// can be found within the bounded history walk.
	if errors.Is(err, github.ErrTruncated) {
		return false, nil
	}
	return failed, err
}

func guardHold(api GuardAPI, head, selected string) (string, error) {
	for i := 0; i < MaxCandidates; i++ {
		commit, err := api.Commit(head)
		if err != nil {
			return "", err
		}
		if SkipDeploy(commit.Commit.Message) {
			return head, nil
		}
		if head == selected || len(commit.Parents) == 0 {
			return "", nil
		}
		head = commit.Parents[0].SHA
	}
	return "", errors.New("automatic selection is outside the inspected branch history; wait for a new CI run")
}

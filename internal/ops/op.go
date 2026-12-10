package ops

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"

	"github.com/visheshgubrani/kajo/internal/api"
)

// Op is a running operation, handed to its Func.
type Op struct {
	ID    string
	EnvID string
	App   string
	Env   string
	Actor api.Actor

	runner *Runner
	log    *liveLog
	// steps is touched only by the operation's own goroutine.
	steps []api.Step
}

// Step ends the current step as succeeded and starts a new one.
func (o *Op) Step(ctx context.Context, name string) {
	now := o.runner.cfg.Now().UTC()
	if n := len(o.steps); n > 0 && o.steps[n-1].State == api.StepRunning {
		o.steps[n-1].State, o.steps[n-1].FinishedAt = api.StepSucceeded, now
	}
	o.steps = append(o.steps, api.Step{Name: name, State: api.StepRunning, StartedAt: now})
	o.saveSteps(ctx)
	o.Logf("==> %s", name)
}

// Logf appends a line to the operation's log.
func (o *Op) Logf(format string, args ...any) {
	o.log.write(o.runner.cfg.Now(), fmt.Sprintf(format, args...))
}

// SetResult records what the operation produced.
func (o *Op) SetResult(ctx context.Context, res api.OpResult) error {
	b, err := json.Marshal(res)
	if err != nil {
		return fmt.Errorf("encode result: %w", err)
	}
	return o.runner.cfg.Store.SetOpResult(ctx, o.ID, string(b))
}

func (o *Op) endSteps(ctx context.Context, state api.OpState) {
	n := len(o.steps)
	if n == 0 || o.steps[n-1].State != api.StepRunning {
		return
	}
	o.steps[n-1].FinishedAt = o.runner.cfg.Now().UTC()
	o.steps[n-1].State = api.StepSucceeded
	if state == api.OpFailed {
		o.steps[n-1].State = api.StepFailed
	}
	o.saveSteps(ctx)
}

func (o *Op) saveSteps(ctx context.Context) {
	if err := o.runner.cfg.Store.SetOpSteps(ctx, o.ID, slices.Clone(o.steps)); err != nil {
		o.runner.cfg.Logger.Error("record operation steps", "op_id", o.ID, "err", err)
	}
}

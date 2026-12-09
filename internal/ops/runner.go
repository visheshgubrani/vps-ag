// Package ops owns operations: starting them under their lock, running them, their logs, and boot recovery.
package ops

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/store"
)

// containers is the slice of the Docker client the runner needs.
type containers interface {
	ListManaged(ctx context.Context, role docker.Role) ([]docker.Container, error)
	RemoveContainer(ctx context.Context, id string) error
}

// Func is the body of an operation. A returned *api.Error becomes the
// operation's error code; any other error is recorded as internal.
type Func func(ctx context.Context, op *Op) error

// Config holds the runner's dependencies.
type Config struct {
	Store  *store.Store
	Docker containers
	LogDir string
	Logger *slog.Logger
	Now    func() time.Time
}

// Runner starts operations and owns the goroutines that run them.
type Runner struct {
	cfg  Config
	jobs chan job
	// stopped is closed when Serve returns, so Start never blocks on a dead runner.
	stopped chan struct{}

	// mu guards live.
	mu   sync.Mutex
	live map[string]*liveLog
}

type job struct {
	op *Op
	fn Func
}

// New returns a runner; call Serve to run operations.
func New(cfg Config) *Runner {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Runner{cfg: cfg, jobs: make(chan job), stopped: make(chan struct{}), live: map[string]*liveLog{}}
}

// Serve runs started operations until ctx is done, then waits for them.
func (r *Runner) Serve(ctx context.Context) {
	defer close(r.stopped)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-r.jobs:
			wg.Go(func() { r.run(ctx, j) })
		}
	}
}

// Start records a running operation holding its environment's lock and hands
// fn to Serve. A held lock returns deploy_locked naming the holder.
func (r *Runner) Start(ctx context.Context, n store.NewOp, fn Func) (*Op, error) {
	row, err := r.cfg.Store.StartOp(ctx, n)
	if locked, ok := errors.AsType[*store.LockedError](err); ok {
		h := locked.Holder
		return nil, api.Errorf(api.CodeDeployLocked, "%s/%s is locked by operation %s (%s, started %s)",
			n.App, n.Env, h.ID, h.Kind, h.StartedAt.Format(time.RFC3339)).
			WithHint("wait for it to finish, then retry").
			WithNext("kajo status")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, api.Errorf(api.CodeNotFound, "no environment %s/%s", n.App, n.Env).WithNext("kajo status")
	}
	if err != nil {
		return nil, err
	}
	lv, err := r.openLog(row.ID)
	if err != nil {
		fctx, cancel := finishContext(ctx)
		defer cancel()
		_ = r.cfg.Store.FinishOp(fctx, row.ID, api.OpFailed, api.CodeInternal, "could not open the operation log")
		return nil, err
	}
	op := &Op{ID: row.ID, EnvID: row.EnvID, App: n.App, Env: n.Env, Actor: n.Actor, runner: r, log: lv, steps: []api.Step{}}
	select {
	case r.jobs <- job{op: op, fn: fn}:
		return op, nil
	case <-r.stopped:
	case <-ctx.Done():
	}
	fctx, cancel := finishContext(ctx)
	defer cancel()
	r.finish(fctx, op, errors.New("daemon is shutting down"))
	return nil, api.Errorf(api.CodeInternal, "the daemon is shutting down").WithHint("retry once it is back")
}

func (r *Runner) run(ctx context.Context, j job) {
	err := j.fn(ctx, j.op)
	fctx, cancel := finishContext(ctx)
	defer cancel()
	r.finish(fctx, j.op, err)
}

// finishTimeout bounds recording an operation's result and its cleanup.
const finishTimeout = 30 * time.Second

// finishContext outlives ctx, because results must be recorded even while
// the daemon stops, but still has a deadline.
func finishContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
}

func (r *Runner) finish(ctx context.Context, op *Op, err error) {
	state, code, msg := api.OpSucceeded, api.Code(""), ""
	if err != nil {
		state = api.OpFailed
		if apiErr, ok := errors.AsType[*api.Error](err); ok {
			code, msg = apiErr.Code, apiErr.Message
		} else {
			code, msg = api.CodeInternal, "internal error; see the daemon log"
			r.cfg.Logger.Error("operation failed", "op_id", op.ID, "err", err)
		}
		op.Logf("error: %s", msg)
	}
	op.endSteps(ctx, state)
	if err := r.cfg.Store.FinishOp(ctx, op.ID, state, code, msg); err != nil {
		r.cfg.Logger.Error("record operation result", "op_id", op.ID, "err", err)
	}
	if state == api.OpFailed {
		if err := r.removeOpContainers(ctx, op.ID); err != nil {
			r.cfg.Logger.Error("remove containers of failed operation", "op_id", op.ID, "err", err)
		}
	}
	r.closeLog(op.ID)
}

// removeOpContainers removes only the containers the operation started, so a
// failure never touches another operation's containers. An operation that
// already switched an environment to its containers keeps them: they serve.
func (r *Runner) removeOpContainers(ctx context.Context, opID string) error {
	live, err := r.cfg.Store.LiveOpIDs(ctx)
	if err != nil {
		return err
	}
	if live[opID] {
		r.cfg.Logger.Warn("failed operation is serving; keeping its containers", "op_id", opID)
		return nil
	}
	cs, err := r.cfg.Docker.ListManaged(ctx, docker.RoleApp)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range cs {
		if c.Labels[docker.LabelOp] == opID {
			errs = append(errs, r.cfg.Docker.RemoveContainer(ctx, c.ID))
		}
	}
	return errors.Join(errs...)
}

// Recover runs at boot: it marks interrupted operations failed and removes
// app containers that belong neither to a runtime generation nor to a
// running operation. A container that can't be removed is logged and left,
// so one stuck container never keeps the daemon from starting.
func (r *Runner) Recover(ctx context.Context) error {
	ids, err := r.cfg.Store.FailRunningOps(ctx, "interrupted by a daemon restart")
	if err != nil {
		return err
	}
	for _, id := range ids {
		r.cfg.Logger.Warn("marked interrupted operation failed", "op_id", id)
	}
	live, err := r.cfg.Store.LiveOpIDs(ctx)
	if err != nil {
		return err
	}
	cs, err := r.cfg.Docker.ListManaged(ctx, docker.RoleApp)
	if err != nil {
		return err
	}
	for _, c := range cs {
		if live[c.Labels[docker.LabelOp]] {
			continue
		}
		r.cfg.Logger.Info("removing orphaned container", "container", c.Name, "op_id", c.Labels[docker.LabelOp])
		if err := r.cfg.Docker.RemoveContainer(ctx, c.ID); err != nil {
			r.cfg.Logger.Error("remove orphaned container", "container", c.Name, "err", err)
		}
	}
	return nil
}

// Get returns the operation with id as the API shows it.
func (r *Runner) Get(ctx context.Context, id string) (api.Operation, error) {
	row, err := r.cfg.Store.Op(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return api.Operation{}, api.Errorf(api.CodeNotFound, "no operation %s", id)
	}
	if err != nil {
		return api.Operation{}, err
	}
	return toAPI(row), nil
}

func toAPI(o store.Operation) api.Operation {
	out := api.Operation{
		ID: o.ID, Kind: o.Kind, App: o.App, Env: o.Env, State: o.State, Steps: o.Steps,
		ReleaseID: o.ReleaseID, Actor: o.Actor, StartedAt: o.StartedAt, FinishedAt: o.FinishedAt,
	}
	if o.ErrorCode != "" {
		out.Error = &api.Error{Code: o.ErrorCode, Message: o.ErrorMessage}
	}
	if o.Result != "" {
		var res api.OpResult
		if err := json.Unmarshal([]byte(o.Result), &res); err == nil {
			out.Result = &res
		}
	}
	return out
}

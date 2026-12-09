package api

import "time"

// ServerInfo is the body of GET /v1/server.
type ServerInfo struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Version        string `json:"version"`
	OS             string `json:"os"`
	Arch           string `json:"arch"`
	CPUs           int    `json:"cpus"`
	MemoryBytes    uint64 `json:"memory_bytes"`
	DiskTotalBytes uint64 `json:"disk_total_bytes"`
	DiskFreeBytes  uint64 `json:"disk_free_bytes"`
}

// OpState is an operation's lifecycle state.
type OpState string

// Operation states.
const (
	OpRunning   OpState = "running"
	OpSucceeded OpState = "succeeded"
	OpFailed    OpState = "failed"
)

// OpKind names what an operation does.
type OpKind string

// Operation kinds.
const (
	OpDeploy OpKind = "deploy"
)

// StepState is a step's lifecycle state.
type StepState string

// Step states.
const (
	StepRunning   StepState = "running"
	StepSucceeded StepState = "succeeded"
	StepFailed    StepState = "failed"
)

// Step is one stage of an operation.
type Step struct {
	Name       string    `json:"name"`
	State      StepState `json:"state"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
}

// Actor is who started an operation, as a snapshot.
type Actor struct {
	TokenID string `json:"token_id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
}

// Operation is the body of GET /v1/ops/{id} and the final SSE event.
type Operation struct {
	ID         string    `json:"id"`
	Kind       OpKind    `json:"kind"`
	App        string    `json:"app,omitzero"`
	Env        string    `json:"env,omitzero"`
	State      OpState   `json:"state"`
	Steps      []Step    `json:"steps"`
	Error      *Error    `json:"error,omitzero"`
	ReleaseID  string    `json:"release_id,omitzero"`
	Result     *OpResult `json:"result,omitzero"`
	Actor      Actor     `json:"actor"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
}

// LogLine is one line of an operation's log, sent as an SSE "log" event.
type LogLine struct {
	Time time.Time `json:"time"`
	Line string    `json:"line"`
}

// SSE event names on GET /v1/ops/{id}/events.
const (
	EventLog = "log"
	EventEnd = "end"
)

// ReleaseState is a release's lifecycle state (D025).
type ReleaseState string

// Release states. Only the deploy that created a release changes its state.
const (
	ReleasePending ReleaseState = "pending"
	ReleaseHealthy ReleaseState = "healthy"
	ReleaseFailed  ReleaseState = "failed"
)

// OpResult is what a finished operation produced.
type OpResult struct {
	// URLs are a deploy's routed addresses, one per host.
	URLs []string `json:"urls,omitempty"`
}

// DeployAccepted is the body of a 202 from POST .../deploys.
type DeployAccepted struct {
	OpID string `json:"op_id"`
}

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

// AppsStatus is the body of GET /v1/apps (C20).
type AppsStatus struct {
	Apps []AppStatus `json:"apps"`
}

// AppStatus is one app environment as status shows it.
type AppStatus struct {
	App string `json:"app"`
	Env string `json:"env"`
	// Release is the current release; nil before the first successful deploy.
	Release    *ReleaseInfo    `json:"release,omitzero"`
	Services   []ServiceStatus `json:"services"`
	LastDeploy *DeployInfo     `json:"last_deploy,omitzero"`
}

// ReleaseInfo identifies a release.
type ReleaseInfo struct {
	ID        string    `json:"id"`
	Seq       int       `json:"seq"`
	GitSHA    string    `json:"git_sha,omitzero"`
	CreatedAt time.Time `json:"created_at"`
}

// DeployInfo is the result of an environment's latest deploy.
type DeployInfo struct {
	OpID       string    `json:"op_id"`
	State      OpState   `json:"state"`
	Error      *Error    `json:"error,omitzero"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
}

// Container and health states in status.
const (
	StateRunning = "running"
	StateMissing = "missing"

	HealthHealthy   = "healthy"
	HealthUnhealthy = "unhealthy"
	HealthUnknown   = "unknown"
)

// ServiceStatus is one service of the current release.
type ServiceStatus struct {
	Name string `json:"name"`
	// State is Docker's container state (running, restarting, exited…), or
	// missing when the container is gone.
	State string `json:"state"`
	// Health is a live probe of the service's health path.
	Health       string      `json:"health"`
	HealthDetail string      `json:"health_detail,omitzero"`
	Image        string      `json:"image"`
	URLs         []URLStatus `json:"urls"`
}

// Certificate states, from the certificate Caddy serves for a host.
const (
	CertValid     = "valid"     // chains to a trusted root and names the host
	CertUntrusted = "untrusted" // served, but not publicly trusted (staging or local CA)
	CertMissing   = "missing"   // no certificate yet: still being obtained, or failing
)

// URLStatus is one routed URL and its certificate.
type URLStatus struct {
	URL  string     `json:"url"`
	Cert CertStatus `json:"cert"`
}

// CertStatus describes the certificate Caddy serves for a host.
type CertStatus struct {
	State     string    `json:"state"`
	Issuer    string    `json:"issuer,omitzero"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	Detail    string    `json:"detail,omitzero"`
}

// Log limits per call (C21).
const (
	MaxLogLines = 200
	MaxLogBytes = 32 << 10
)

// AppLogLine is one line of an app's container log.
type AppLogLine struct {
	Time    time.Time `json:"time"`
	Service string    `json:"service"`
	Line    string    `json:"line"`
}

// AppLogs is the body of GET .../logs without follow.
type AppLogs struct {
	Lines []AppLogLine `json:"lines"`
	// Cursor pages back: pass it as cursor for the lines before these.
	// Empty when there are no older lines.
	Cursor string `json:"cursor,omitzero"`
}

// SSE event of GET .../logs?follow=true; each carries an AppLogLine.
const EventAppLog = "line"

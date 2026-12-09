// Package api owns the daemon API contract: request and response types, error codes, and their exit codes.
package api

import (
	"fmt"
	"net/http"
)

// Code is a stable, machine-readable error code.
type Code string

// Error codes. Codes are never renamed or reused; new ones are added.
const (
	CodeInternal          Code = "internal"
	CodeNotFound          Code = "not_found"
	CodeMissingFlag       Code = "missing_flag"
	CodeConnectInvalid    Code = "connect_invalid"
	CodeUnauthorized      Code = "unauthorized"
	CodeRateLimited       Code = "rate_limited"
	CodeCertMismatch      Code = "cert_mismatch"
	CodeAPIUnreachable    Code = "api_unreachable"
	CodeSSHFailed         Code = "ssh_failed"
	CodeUnsupportedOS     Code = "unsupported_os"
	CodeDockerTooOld      Code = "docker_too_old"
	CodeDockerUnavailable Code = "docker_unavailable"
	CodePortsBusy         Code = "ports_busy"
	CodeSubnetConflict    Code = "subnet_conflict"
	CodeFirewallBlocks    Code = "firewall_blocks"
	CodeManifestInvalid   Code = "manifest_invalid"
	CodeManifestMissing   Code = "manifest_missing"
	CodeUploadInvalid     Code = "upload_invalid"
	CodeUploadTooLarge    Code = "upload_too_large"
	CodeEnvUnsupported    Code = "env_unsupported"
	CodePublicIPUnknown   Code = "public_ip_unknown"
	CodeDeployLocked      Code = "deploy_locked"
	CodeDomainTaken       Code = "domain_taken"
	CodeBuildFailed       Code = "build_failed"
	CodeBuildOOM          Code = "build_oom"
	CodeHealthCheckFailed Code = "health_check_failed"
)

// Exit codes, one per error class. They are part of the CLI contract.
const (
	ExitOK         = 0
	ExitInternal   = 1
	ExitUsage      = 2
	ExitNotFound   = 3
	ExitConflict   = 4
	ExitAuth       = 5
	ExitConnection = 6
	ExitPreflight  = 7
	ExitDeploy     = 8
)

type codeInfo struct {
	exit   int
	status int
}

var codes = map[Code]codeInfo{
	CodeInternal:          {ExitInternal, http.StatusInternalServerError},
	CodeNotFound:          {ExitNotFound, http.StatusNotFound},
	CodeMissingFlag:       {ExitUsage, http.StatusBadRequest},
	CodeConnectInvalid:    {ExitUsage, http.StatusBadRequest},
	CodeUnauthorized:      {ExitAuth, http.StatusUnauthorized},
	CodeRateLimited:       {ExitAuth, http.StatusTooManyRequests},
	CodeCertMismatch:      {ExitAuth, http.StatusBadGateway},
	CodeAPIUnreachable:    {ExitConnection, http.StatusBadGateway},
	CodeSSHFailed:         {ExitConnection, http.StatusBadGateway},
	CodeUnsupportedOS:     {ExitPreflight, http.StatusUnprocessableEntity},
	CodeDockerTooOld:      {ExitPreflight, http.StatusUnprocessableEntity},
	CodeDockerUnavailable: {ExitPreflight, http.StatusUnprocessableEntity},
	CodePortsBusy:         {ExitPreflight, http.StatusUnprocessableEntity},
	CodeSubnetConflict:    {ExitPreflight, http.StatusUnprocessableEntity},
	CodeFirewallBlocks:    {ExitPreflight, http.StatusUnprocessableEntity},
	CodeManifestInvalid:   {ExitUsage, http.StatusBadRequest},
	CodeManifestMissing:   {ExitUsage, http.StatusBadRequest},
	CodeUploadInvalid:     {ExitUsage, http.StatusBadRequest},
	CodeUploadTooLarge:    {ExitUsage, http.StatusRequestEntityTooLarge},
	CodeEnvUnsupported:    {ExitUsage, http.StatusBadRequest},
	CodePublicIPUnknown:   {ExitUsage, http.StatusBadRequest},
	CodeDeployLocked:      {ExitConflict, http.StatusConflict},
	CodeDomainTaken:       {ExitConflict, http.StatusConflict},
	CodeBuildFailed:       {ExitDeploy, http.StatusUnprocessableEntity},
	CodeBuildOOM:          {ExitDeploy, http.StatusUnprocessableEntity},
	CodeHealthCheckFailed: {ExitDeploy, http.StatusUnprocessableEntity},
}

// ExitCode returns the CLI exit code for c; unknown codes map to ExitInternal.
func (c Code) ExitCode() int {
	if i, ok := codes[c]; ok {
		return i.exit
	}
	return ExitInternal
}

// HTTPStatus returns the HTTP status the daemon answers with for c.
func (c Code) HTTPStatus() int {
	if i, ok := codes[c]; ok {
		return i.status
	}
	return http.StatusInternalServerError
}

// Known reports whether c is a code this version defines.
func (c Code) Known() bool {
	_, ok := codes[c]
	return ok
}

// Error is a user-facing failure. It is the JSON error body of the API and of
// every CLI command run with --json.
type Error struct {
	Code    Code     `json:"code"`
	Message string   `json:"message"`
	Hint    string   `json:"hint,omitzero"`
	Next    []string `json:"next,omitempty"`
	// Findings lists every problem when one check finds several, such as
	// preflight (C3); Code is the first finding's.
	Findings []Finding `json:"findings,omitempty"`
}

// Finding is one problem a check found.
type Finding struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
}

// Errorf builds an *Error with a formatted message.
func Errorf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// WithHint sets the hint and returns e.
func (e *Error) WithHint(hint string) *Error {
	e.Hint = hint
	return e
}

// WithNext sets the follow-up commands and returns e.
func (e *Error) WithNext(next ...string) *Error {
	e.Next = next
	return e
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

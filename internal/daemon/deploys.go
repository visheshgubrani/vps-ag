package daemon

import (
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/deploy"
)

// Multipart part names of POST .../deploys, in the order the CLI sends them.
// The source part comes last and is streamed, never buffered.
const (
	partManifest = "manifest"
	partGitSHA   = "git_sha"
	partPublicIP = "public_ip"
	partSource   = "source"
	maxFieldSize = 1 << 20
)

func (s *Server) deployCreate(w http.ResponseWriter, r *http.Request) {
	if s.deploys == nil {
		writeError(w, r, s.log, api.Errorf(api.CodeInternal, "deploys are not available on this daemon"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.deploys.MaxUpload()+2*maxFieldSize)
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, r, s.log, api.Errorf(api.CodeUploadInvalid, "expected a multipart/form-data body"))
		return
	}
	req := deploy.Request{App: r.PathValue("app"), Env: r.PathValue("env"), Actor: actorFrom(r)}
	for req.Source == nil {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeError(w, r, s.log, api.Errorf(api.CodeUploadInvalid, "malformed multipart body"))
			return
		}
		switch part.FormName() {
		case partManifest:
			req.Manifest, err = readField(part)
		case partGitSHA:
			var b []byte
			b, err = readField(part)
			req.GitSHA = strings.TrimSpace(string(b))
		case partPublicIP:
			var b []byte
			b, err = readField(part)
			req.PublicIP = strings.TrimSpace(string(b))
		case partSource:
			req.Source = part
		default:
			err = api.Errorf(api.CodeUploadInvalid, "unknown part %q", part.FormName())
		}
		if err != nil {
			writeError(w, r, s.log, err)
			return
		}
	}
	if req.Manifest == nil {
		writeError(w, r, s.log, api.Errorf(api.CodeManifestMissing, "the deploy has no kajo.yaml").
			WithHint("run kajo deploy in the directory that holds kajo.yaml"))
		return
	}
	if req.Source == nil {
		writeError(w, r, s.log, api.Errorf(api.CodeUploadInvalid, "the deploy has no source"))
		return
	}
	opID, err := s.deploys.Accept(r.Context(), req)
	if err != nil {
		writeError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusAccepted, api.DeployAccepted{OpID: opID})
}

func readField(p *multipart.Part) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(p, maxFieldSize+1))
	if err != nil {
		return nil, api.Errorf(api.CodeUploadInvalid, "malformed %s part", p.FormName())
	}
	if len(b) > maxFieldSize {
		return nil, api.Errorf(api.CodeUploadInvalid, "the %s part is over 1 MB", p.FormName())
	}
	return b, nil
}

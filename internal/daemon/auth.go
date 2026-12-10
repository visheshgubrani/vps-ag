package daemon

import (
	"context"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/secret"
	"github.com/visheshgubrani/kajo/internal/store"
)

// touchInterval bounds how often a token's last_used_at is written.
const touchInterval = time.Minute

// authenticate rejects requests without a valid token and locks out IPs
// that fail too often. The token value is never logged.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		now := s.now()
		if s.limiter.blocked(ip, now) {
			w.Header().Set("Retry-After", strconv.Itoa(int(blockDuration.Seconds())))
			writeError(w, r, s.log, api.Errorf(api.CodeRateLimited, "too many failed authentications from this address").
				WithHint("wait 10 minutes, then retry with a valid token"))
			return
		}
		tok, err := s.lookupToken(r)
		if err != nil {
			if !errors.Is(err, errInvalidToken) {
				writeError(w, r, s.log, err)
				return
			}
			s.limiter.fail(ip, now)
			writeError(w, r, s.log, api.Errorf(api.CodeUnauthorized, "missing or invalid token").
				WithHint("check the context's token, or KAJO_CONNECT").
				WithNext("kajo context list"))
			return
		}
		if now.Sub(tok.LastUsedAt) >= touchInterval {
			if err := s.store.TouchToken(r.Context(), tok.ID, now); err != nil {
				s.log.Warn("record token use", "token_id", tok.ID, "err", err)
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, api.Actor{
			TokenID: tok.ID, Name: tok.Name, Kind: tok.Kind,
		})))
	})
}

type actorKey struct{}

// actorFrom returns the authenticated caller, as recorded on operations.
func actorFrom(r *http.Request) api.Actor {
	a, _ := r.Context().Value(actorKey{}).(api.Actor)
	return a
}

var errInvalidToken = errors.New("invalid token")

func (s *Server) lookupToken(r *http.Request) (store.Token, error) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || raw == "" {
		return store.Token{}, errInvalidToken
	}
	hash := secret.HashToken(raw)
	tok, err := s.store.TokenByHash(r.Context(), hash)
	if errors.Is(err, store.ErrNotFound) {
		return store.Token{}, errInvalidToken
	}
	if err != nil {
		return store.Token{}, err
	}
	if subtle.ConstantTimeCompare([]byte(tok.Hash), []byte(hash)) != 1 {
		return store.Token{}, errInvalidToken
	}
	now := s.now()
	if !tok.RevokedAt.IsZero() || (!tok.ExpiresAt.IsZero() && !now.Before(tok.ExpiresAt)) {
		return store.Token{}, errInvalidToken
	}
	return tok, nil
}

// clientIP is the TCP peer address; no proxy headers are trusted.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

package install

import (
	"context"

	"github.com/visheshgubrani/kajo/internal/secret"
	"github.com/visheshgubrani/kajo/internal/store"
)

// IssueOwnerToken creates an owner token and returns its value, which is
// shown once and never stored.
func IssueOwnerToken(ctx context.Context, st *store.Store) (secret.Value, error) {
	tok := secret.NewToken()
	_, err := st.InsertToken(ctx, store.Token{
		Hash:   secret.HashToken(tok.Reveal()),
		Name:   "owner",
		Kind:   "human",
		Role:   "owner",
		Scopes: []string{"*"},
	})
	if err != nil {
		return secret.Value{}, err
	}
	return tok, nil
}

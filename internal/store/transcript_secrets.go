package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/peasant-labs/peasant/internal/findings"
	"github.com/peasant-labs/peasant/internal/indexformat"
	"github.com/peasant-labs/peasant/internal/ingest"
	"github.com/peasant-labs/peasant/internal/redactchoice"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// savedCopy names one copy of a session.
type savedCopy struct {
	session    ingest.SessionID
	generation string
}

// secretCache keeps which secrets a copy holds, by their names. A copy does not
// change, and reading one for the first time runs every rule over it.
type secretCache struct {
	mu     sync.Mutex
	copies map[savedCopy][]redactchoice.Secret
}

// cachedCopies is how many copies are kept before the cache starts again.
const cachedCopies = 4096

func (c *secretCache) get(copy savedCopy) ([]redactchoice.Secret, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	secrets, ok := c.copies[copy]
	return secrets, ok
}

func (c *secretCache) put(copy savedCopy, secrets []redactchoice.Secret) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.copies == nil || len(c.copies) >= cachedCopies {
		c.copies = map[savedCopy][]redactchoice.Secret{}
	}
	c.copies[copy] = secrets
}

// sqlSessionsUnder selects the sessions that ?1 started. The candidates come
// from the two indexes, and the parent decides.
var sqlSessionsUnder = `SELECT s.session_id FROM sessions s WHERE s.session_id IN (
  SELECT session_id FROM sessions WHERE parent_id = ?1
  UNION SELECT session_id FROM session_relationship_evidence WHERE target_local_id = ?1 AND kind = 'started_by'
) AND ` + LogicalParentSQL("s") + ` = ?1`

// transcriptOnConn returns the sessions of the transcript of id.
func transcriptOnConn(conn *sqlite.Conn, id ingest.SessionID) ([]ingest.SessionID, error) {
	read := func(query, of string) (found []string, err error) {
		err = sqlitex.Execute(conn, query, &sqlitex.ExecOptions{
			Args: []any{of},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				if one := stmt.ColumnText(0); one != "" {
					found = append(found, one)
				}
				return nil
			},
		})
		if err != nil {
			return nil, fmt.Errorf("store: read which sessions belong to session %s: %w", id, err)
		}
		return found, nil
	}
	top := string(id)
	for seen := map[string]bool{}; !seen[top]; {
		seen[top] = true
		parent, err := read(`SELECT `+LogicalParentSQL("s")+` FROM sessions s WHERE s.session_id = ?1`, top)
		if err != nil {
			return nil, err
		}
		if len(parent) > 0 {
			top = parent[0]
		}
	}
	members := map[string]bool{top: true}
	for next := []string{top}; len(next) > 0; next = next[1:] {
		under, err := read(sqlSessionsUnder, next[0])
		if err != nil {
			return nil, err
		}
		for _, one := range under {
			if !members[one] {
				members[one] = true
				next = append(next, one)
			}
		}
	}
	members[string(id)] = true
	var sessions []ingest.SessionID
	for _, one := range slices.Sorted(maps.Keys(members)) {
		sessions = append(sessions, ingest.SessionID(one))
	}
	return sessions, nil
}

// noLongerLeftInOnConn takes back that a secret was left in, in every session of
// the transcript, as leaving it in counted in all of them.
func noLongerLeftInOnConn(conn *sqlite.Conn, id ingest.SessionID, names []findings.Digest) error {
	if len(names) == 0 {
		return nil
	}
	sessions, err := transcriptOnConn(conn, id)
	if err != nil {
		return err
	}
	for _, session := range sessions {
		for _, name := range names {
			if err := writeChoiceOnConn(conn, session, `DELETE FROM session_redaction_choices WHERE session_id = ?1 AND kind = 'text' AND name = ?2 AND decision = 'leave_in'`, name[:]); err != nil {
				return err
			}
		}
	}
	return nil
}

// addSecretsOnConn adds to the choices what Peasant's own rules recognised as a
// secret anywhere in the transcript, and what the person left in there.
func (s *Store) addSecretsOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, choices *RedactionChoices) error {
	sessions, err := transcriptOnConn(conn, id)
	if err != nil {
		return err
	}
	for _, session := range sessions {
		secrets, err := s.secretsOfOnConn(ctx, conn, session)
		if err != nil {
			return err
		}
		choices.Secrets = append(choices.Secrets, secrets...)
	}
	if choices.Secrets = redactchoice.MergeSecrets(choices.Secrets); len(choices.Secrets) == 0 {
		return nil
	}
	for _, session := range sessions {
		err := sqlitex.Execute(conn, `SELECT name FROM session_redaction_choices WHERE session_id = ?1 AND decision = 'leave_in' AND kind = 'text' AND rule <> ?2`, &sqlitex.ExecOptions{
			Args: []any{string(session), redactchoice.InsideWord},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				var name findings.Digest
				stmt.ColumnBytes(0, name[:])
				choices.LeftIn = append(choices.LeftIn, name)
				return nil
			},
		})
		if err != nil {
			return fmt.Errorf("store: read what was left in in session %s: %w", session, err)
		}
	}
	return nil
}

// secretsOfOnConn returns the secrets of a session, in the copy it has now and in
// the one under review. A session that cannot be read has none: nothing of it is
// published, and it does not hold back the other ones.
func (s *Store) secretsOfOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID) (secrets []redactchoice.Secret, err error) {
	active, err := readActiveGenerationOnConn(conn, id)
	if errors.Is(err, indexformat.ErrSnapshotNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	generations := []string{""}
	if active != nil {
		generations[0] = *active
	}
	if review, err := sessionReviewOnConn(conn, id); err == nil && review.GenerationID != generations[0] {
		generations = append(generations, review.GenerationID)
	}
	for i, generation := range generations {
		of := savedCopy{session: id, generation: generation}
		known, ok := s.secrets.get(of)
		if !ok || generation == "" {
			entries, err := s.entriesOfOnConn(ctx, conn, of, i == 0)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err != nil {
				continue
			}
			if known, err = s.secretsIn(entries); err != nil {
				return nil, err
			}
			s.secrets.put(of, known)
		}
		secrets = append(secrets, known...)
	}
	return secrets, nil
}

func (s *Store) entriesOfOnConn(ctx context.Context, conn *sqlite.Conn, of savedCopy, current bool) (entries []schema.SessionEntry, err error) {
	if !current {
		snapshot, err := harmonizedReadSnapshotModeOnConn(conn, of.session, of.generation, true)
		return snapshot.Main.Entries, err
	}
	input, err := s.committedPublicationInputOnConn(ctx, conn, of.session, ingest.SessionReadSelection{LastGood: true})
	entries = input.Entries
	if err == nil && input.Generation != nil {
		for _, earlier := range input.Generation.Earlier {
			entries = append(slices.Clip(entries), earlier.Content.Entries...)
		}
	}
	return entries, err
}

func (s *Store) secretsIn(entries []schema.SessionEntry) ([]redactchoice.Secret, error) {
	var texts []string
	for _, entry := range entries {
		texts = append(texts, redactchoice.TextsOf(entry)...)
		if entry.Extra != nil {
			texts = append(texts, *entry.Extra)
		}
	}
	secrets, err := s.RedactionKey().SecretsIn(texts)
	if err != nil {
		return nil, fmt.Errorf("store: look for passwords in a session: %w", err)
	}
	return secrets, nil
}

// keptSecret stands in place of where a redaction was seen when it is no choice of
// the person, but a secret that a rule recognised in a session that was pruned.
var keptSecret = redactchoice.Anchor{2}

func (c RedactionChoice) isKeptSecret() bool {
	return c.Decision == DecisionRedact && slices.Equal(c.Seen, []redactchoice.Anchor{keptSecret})
}

// takeKeptSecrets moves the secrets that a prune kept from the choices of the
// person to where they belong.
func (c *RedactionChoices) takeKeptSecrets() {
	for _, list := range []*[]RedactionChoice{&c.Own, &c.Elsewhere} {
		*list = slices.DeleteFunc(*list, func(choice RedactionChoice) bool {
			if !choice.isKeptSecret() {
				return false
			}
			c.Secrets = append(c.Secrets, redactchoice.Secret{Text: choice.Text})
			return true
		})
	}
}

// keepSecretsOfPrunedOnConn keeps a secret redacted in the sessions that stay
// when the only session in which a rule recognised it goes. Each session that
// holds it gets the names of it. One that does not hold it gets nothing, as the
// names would say more than that session does.
func (s *Store) keepSecretsOfPrunedOnConn(ctx context.Context, conn *sqlite.Conn, pruned []string) error {
	done := map[ingest.SessionID]bool{}
	for _, id := range pruned {
		sessions, err := transcriptOnConn(conn, ingest.SessionID(id))
		if err != nil {
			return err
		}
		sessions = slices.DeleteFunc(sessions, func(one ingest.SessionID) bool { return done[one] || slices.Contains(pruned, string(one)) })
		if len(sessions) == 0 {
			continue // the whole transcript goes
		}
		known := map[findings.Digest]bool{}
		for _, session := range sessions {
			secrets, err := s.secretsOfOnConn(ctx, conn, session)
			if err != nil {
				return err
			}
			for _, secret := range secrets {
				known[secret.Name] = true
			}
		}
		for _, session := range sessions {
			done[session] = true
			if err := s.keepSecretsInOnConn(ctx, conn, session, known); err != nil {
				return err
			}
		}
	}
	for _, id := range pruned {
		if err := writeChoiceOnConn(conn, ingest.SessionID(id), `DELETE FROM session_redaction_choices WHERE session_id = ?1 AND decision = 'redact' AND seen = ?2`, encodeAnchors([]redactchoice.Anchor{keptSecret})); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) keepSecretsInOnConn(ctx context.Context, conn *sqlite.Conn, id ingest.SessionID, known map[findings.Digest]bool) error {
	choices, err := redactionChoicesOnConn(conn, id)
	if err != nil {
		return err
	}
	if err := s.addSecretsOnConn(ctx, conn, id, &choices); err != nil {
		return err
	}
	var kept []RedactionChoice
	for _, secret := range choices.Set(s.RedactionKey()).Secrets {
		if !known[secret.Name] {
			kept = append(kept, RedactionChoice{Kind: ChoiceText, Decision: DecisionRedact, Text: secret})
		}
	}
	if len(kept) == 0 {
		return nil
	}
	input, err := s.committedPublicationInputOnConn(ctx, conn, id, ingest.SessionReadSelection{LastGood: true})
	if err != nil {
		return fmt.Errorf("store: keep the passwords of session %s redacted: %w", id, err)
	}
	NoteSeen(s.RedactionKey(), kept, input.Entries)
	for _, choice := range kept {
		if len(choice.Seen) == 0 {
			continue
		}
		choice.Seen = []redactchoice.Anchor{keptSecret}
		if err := putChoiceOnConn(conn, id, choice, choice.ChosenAtMs); err != nil {
			return err
		}
	}
	return nil
}

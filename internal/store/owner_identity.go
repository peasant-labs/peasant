package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite"
	"github.com/peasant-labs/peasant/third_party/zombiezen-sqlite/sqlitex"
	"github.com/peasant-labs/schema"
)

// UnknownArtifactIdentity is the projected-but-withheld identity: the reader
// knows the server projects owners, but the stored evidence does not name one.
func UnknownArtifactIdentity() *schema.LocalArtifactIdentity {
	return &schema.LocalArtifactIdentity{Kind: schema.LocalArtifactIdentityKindUnknown}
}

// LocalArtifactIdentityFor maps one local artifact's claim pointer to its
// identity. It is pure: it reads no credentials and consults no sign-in
// state, so an account switch can never change what a stored claim says.
//
//   - A non-empty claim pointer joins the claim log. A claim that is present
//     and carries a normalizable Village account yields kind village with the
//     claim id and the username snapshot (omitted when empty). A dangling or
//     partial claim yields kind unknown, never a fallback to the local holder.
//   - A nil claim pointer yields kind local when a local owner row exists,
//     and kind unknown when none does.
func LocalArtifactIdentityFor(localOwnerID string, claimID *string, claims map[string]OwnerClaim) *schema.LocalArtifactIdentity {
	if claimID != nil && *claimID != "" {
		claim, ok := claims[*claimID]
		if !ok {
			return UnknownArtifactIdentity()
		}
		return villageArtifactIdentity(claim)
	}
	if strings.TrimSpace(localOwnerID) != "" {
		id := localOwnerID
		return &schema.LocalArtifactIdentity{
			Kind:         schema.LocalArtifactIdentityKindLocal,
			LocalOwnerID: &id,
		}
	}
	return UnknownArtifactIdentity()
}

func villageArtifactIdentity(claim OwnerClaim) *schema.LocalArtifactIdentity {
	if claim.ID == "" || strings.TrimSpace(claim.VillageURL) == "" || strings.TrimSpace(claim.UserID) == "" {
		return UnknownArtifactIdentity()
	}
	scope, err := schema.NormalizeCollectiveObservationScope(claim.VillageURL, schema.VillageUUID(claim.UserID))
	if err != nil {
		return UnknownArtifactIdentity()
	}
	url := scope.VillageURL
	user := scope.UserID
	claimID := claim.ID
	identity := &schema.LocalArtifactIdentity{
		Kind:       schema.LocalArtifactIdentityKindVillage,
		VillageURL: &url,
		UserID:     &user,
		ClaimID:    &claimID,
	}
	if strings.TrimSpace(claim.UsernameSnapshot) != "" {
		username := claim.UsernameSnapshot
		identity.Username = &username
	}
	return identity
}

// ForeignArtifactIdentity maps a pulled artifact's manifest identity to its
// wire identity. It fails closed to unknown on a partial identity: a pulled
// row is never attributed to the local holder or to a claim, and no Village
// URL is ever fabricated from a bare host.
func ForeignArtifactIdentity(villageURL, userID, username string) *schema.LocalArtifactIdentity {
	if strings.TrimSpace(villageURL) == "" || strings.TrimSpace(userID) == "" {
		return UnknownArtifactIdentity()
	}
	scope, err := schema.NormalizeCollectiveObservationScope(villageURL, schema.VillageUUID(userID))
	if err != nil {
		return UnknownArtifactIdentity()
	}
	url := scope.VillageURL
	user := scope.UserID
	identity := &schema.LocalArtifactIdentity{
		Kind:       schema.LocalArtifactIdentityKindForeign,
		VillageURL: &url,
		UserID:     &user,
	}
	if strings.TrimSpace(username) != "" {
		name := username
		identity.Username = &name
	}
	return identity
}

// ClaimsByID reads the claim-log entries named by ids in bounded batches.
// An id that names no entry is absent from the result; callers fail closed
// for it rather than guessing.
func (s *Store) ClaimsByID(ctx context.Context, ids []string) (map[string]OwnerClaim, error) {
	if len(uniqueNonEmptyStrings(ids)) == 0 {
		return map[string]OwnerClaim{}, nil
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("read owner claims by id: take SQLite connection: %w", err)
	}
	defer s.pool.Put(conn)
	claims, err := readClaimsOnConn(conn, ids)
	if err != nil {
		return nil, fmt.Errorf("read owner claims by id: %w; retry after repairing local store access", err)
	}
	return claims, nil
}

// ArtifactOwners resolves the projected identity for artifacts keyed by their
// artifact id, given each artifact's claim pointer (nil when unclaimed). It
// reads the local owner and the named claim entries in bulk; no credentials
// are consulted. Every named artifact is present in the result, with kind
// unknown when its evidence does not name an owner.
func (s *Store) ArtifactOwners(ctx context.Context, claimIDByArtifact map[string]*string) (map[string]*schema.LocalArtifactIdentity, error) {
	result := make(map[string]*schema.LocalArtifactIdentity, len(claimIDByArtifact))
	if len(claimIDByArtifact) == 0 {
		return result, nil
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolve artifact owners: take SQLite connection: %w", err)
	}
	defer s.pool.Put(conn)
	localOwnerID, err := localOwnerIDOnConn(conn)
	if err != nil {
		return nil, err
	}
	claimIDs := make([]string, 0, len(claimIDByArtifact))
	for _, claimID := range claimIDByArtifact {
		if claimID != nil {
			claimIDs = append(claimIDs, *claimID)
		}
	}
	claims, err := readClaimsOnConn(conn, claimIDs)
	if err != nil {
		return nil, fmt.Errorf("resolve artifact owners: read claim entries: %w; retry after repairing local store access", err)
	}
	for artifactID, claimID := range claimIDByArtifact {
		result[artifactID] = LocalArtifactIdentityFor(localOwnerID, claimID, claims)
	}
	return result, nil
}

// SessionOwners resolves the projected identity for the named sessions from
// their stored claim pointers in bulk. A session id that names no stored
// session is absent from the result.
func (s *Store) SessionOwners(ctx context.Context, sessionIDs []string) (map[string]*schema.LocalArtifactIdentity, error) {
	result := make(map[string]*schema.LocalArtifactIdentity)
	if len(sessionIDs) == 0 {
		return result, nil
	}
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolve session owners: take SQLite connection: %w", err)
	}
	defer s.pool.Put(conn)
	claimBySession := make(map[string]*string, len(sessionIDs))
	unique := uniqueNonEmptyStrings(sessionIDs)
	for start := 0; start < len(unique); start += indexFormatReadBatchSize {
		batch := unique[start:min(start+indexFormatReadBatchSize, len(unique))]
		query := `SELECT session_id, owner_claim_id FROM sessions WHERE session_id IN (` + sqlPlaceholders(len(batch)) + `)`
		if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
			Args: sessionIDArgs(batch),
			ResultFunc: func(stmt *sqlite.Stmt) error {
				id := stmt.ColumnText(0)
				if stmt.ColumnType(1) != sqlite.TypeNull {
					claimID := stmt.ColumnText(1)
					claimBySession[id] = &claimID
				} else {
					claimBySession[id] = nil
				}
				return nil
			},
		}); err != nil {
			return nil, fmt.Errorf("resolve session owners: read claim pointers: %w; retry after repairing local store access", err)
		}
	}
	if len(claimBySession) == 0 {
		return result, nil
	}
	localOwnerID, err := localOwnerIDOnConn(conn)
	if err != nil {
		return nil, err
	}
	claimIDs := make([]string, 0, len(claimBySession))
	for _, claimID := range claimBySession {
		if claimID != nil {
			claimIDs = append(claimIDs, *claimID)
		}
	}
	claims, err := readClaimsOnConn(conn, claimIDs)
	if err != nil {
		return nil, fmt.Errorf("resolve session owners: read claim entries: %w; retry after repairing local store access", err)
	}
	for sessionID, claimID := range claimBySession {
		result[sessionID] = LocalArtifactIdentityFor(localOwnerID, claimID, claims)
	}
	return result, nil
}

// readClaimsOnConn reads the named claim entries on an open connection in
// bounded batches. An id naming no entry stays absent.
func readClaimsOnConn(conn *sqlite.Conn, ids []string) (map[string]OwnerClaim, error) {
	claims := make(map[string]OwnerClaim)
	unique := uniqueNonEmptyStrings(ids)
	for start := 0; start < len(unique); start += indexFormatReadBatchSize {
		batch := unique[start:min(start+indexFormatReadBatchSize, len(unique))]
		query := `SELECT id, local_owner_id, village_url, user_id, username_snapshot, claimed_at, source
FROM owner_claims WHERE id IN (` + sqlPlaceholders(len(batch)) + `)`
		if err := sqlitex.ExecuteTransient(conn, query, &sqlitex.ExecOptions{
			Args: sessionIDArgs(batch),
			ResultFunc: func(stmt *sqlite.Stmt) error {
				claim := OwnerClaim{
					ID:               stmt.ColumnText(0),
					LocalOwnerID:     stmt.ColumnText(1),
					VillageURL:       stmt.ColumnText(2),
					UserID:           stmt.ColumnText(3),
					UsernameSnapshot: stmt.ColumnText(4),
					ClaimedAt:        stmt.ColumnInt64(5),
					Source:           ClaimSource(stmt.ColumnText(6)),
				}
				claims[claim.ID] = claim
				return nil
			},
		}); err != nil {
			return nil, err
		}
	}
	return claims, nil
}

func localOwnerIDOnConn(conn *sqlite.Conn) (string, error) {
	owner, err := readLocalOwnerOnConn(conn)
	if err != nil {
		return "", err
	}
	if owner == nil {
		return "", nil
	}
	return owner.ID, nil
}

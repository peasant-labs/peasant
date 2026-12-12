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
//     and kind unknown when none does. A non-nil empty claim pointer is a
//     claim pointer that names nothing: kind unknown, never the local holder.
func LocalArtifactIdentityFor(localOwnerID string, claimID *string, claims map[string]OwnerClaim) *schema.LocalArtifactIdentity {
	if claimID != nil {
		if *claimID == "" {
			return UnknownArtifactIdentity()
		}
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

package pull

import (
	"encoding/json"

	"github.com/peasant-labs/peasant/internal/defaults"
	"github.com/peasant-labs/peasant/internal/village"
	"github.com/peasant-labs/schema"
)

// publicPersonColumns returns the account id and username the pull manifest and
// the local index keep for a person: a profile's, or two empty strings for a
// person the village shows this viewer anonymously. Nothing of an anonymous
// person is stored, so a hidden person's identity never reaches the disk.
func publicPersonColumns(person schema.VillagePublicOwner) (id, username string) {
	if !person.IsProfile() {
		return "", ""
	}
	return person.ID.String(), person.Username
}

// readerMeta returns a copy of meta whose owner is as this CLI may show them
// (see village.PublicOwnerForReader), with no project name beside an anonymous
// owner. The pipeline applies it to whatever its
// reader returned before it stores or re-encodes the metadata.
func readerMeta(meta *schema.PullTranscriptInfo) *schema.PullTranscriptInfo {
	out := *meta
	out.AnnotationIdentityRevision = cloneAnnotationIdentityRevision(meta.AnnotationIdentityRevision)
	if out.AnnotationIdentityRevision != nil && *out.AnnotationIdentityRevision < 0 {
		// The schema defines a negative revision as invalid; the stored form
		// of an unknown revision is omission, so a negative listed value is
		// normalized to absent at this storage boundary.
		out.AnnotationIdentityRevision = nil
	}
	out.Owner = village.PublicOwnerForReader(meta.Owner)
	if !out.Owner.IsProfile() {
		// The repository identifies an anonymous owner; the village withholds
		// it, and this CLI keeps none that arrives anyway.
		out.ProjectName = nil
	}
	return &out
}

// projectNameColumn returns the project name the local index keeps: the
// served name, or an empty string when the village withheld or never recorded
// it.
func projectNameColumn(name *string) string {
	if name == nil {
		return ""
	}
	return *name
}

// readerAnnotations returns a copy of annotations whose authors are as this CLI
// may show them. Beside a transcript owner who is anonymous to this viewer,
// the repository-identifying targets (the project hash and the file path) are
// dropped, as the village withholds them, so none that arrives is kept.
func readerAnnotations(annotations []schema.PullAnnotation, transcriptOwner schema.VillagePublicOwner) []schema.PullAnnotation {
	if annotations == nil {
		return nil
	}
	anonymousOwner := !transcriptOwner.IsProfile()
	out := make([]schema.PullAnnotation, len(annotations))
	for i := range annotations {
		out[i] = annotations[i]
		out[i].Author = village.PublicOwnerForReader(annotations[i].Author)
		if anonymousOwner {
			out[i].TargetProjectHash = nil
			out[i].TargetFilePath = nil
		}
	}
	return out
}

// viewerAccount is the requester's village account as the public owner type
// names it, for the IsAccount "is this mine" check.
func (p *Pipeline) viewerAccount() schema.VillageUUID {
	return schema.VillageUUID(p.creds.UserID)
}

// storedOwnerChanged reports whether the owner a stored manifest names differs
// from the owner the village now shows: another kind, account or username.
func storedOwnerChanged(manifest PullManifest, owner schema.VillagePublicOwner) bool {
	id, username := publicPersonColumns(owner)
	return manifest.OwnerUserID != id || manifest.OwnerUsername != username
}

// storedHasProfileAuthor reports whether a stored manifest names any
// annotation author, which only a fresh annotation read can confirm is still
// shown.
func storedHasProfileAuthor(manifest PullManifest) bool {
	for _, a := range manifest.Annotations {
		if a.AuthorUserID != "" || a.AuthorUsername != "" {
			return true
		}
	}
	return false
}

// storedAuthorsChanged reports whether an annotation the manifest records is
// now authored, as the village shows it, by a different kind, account or
// username. Annotations present on only one side are left to the existing
// annotation currency rules.
func storedAuthorsChanged(manifest PullManifest, fresh []ManifestAnnotation) bool {
	current := make(map[string]ManifestAnnotation, len(fresh))
	for _, a := range fresh {
		current[a.ContentHash] = a
	}
	for _, stored := range manifest.Annotations {
		if now, ok := current[stored.ContentHash]; ok && now != stored {
			return true
		}
	}
	return false
}

// cloneAnnotationIdentityRevision returns a copy of a revision pointer's
// value, or nil for nil, so the copy never aliases the source meta's revision
// pointer (mutating or retaining one cannot mutate the other).
func cloneAnnotationIdentityRevision(revision *int64) *int64 {
	if revision == nil {
		return nil
	}
	value := *revision
	return &value
}

// annotationIdentityRevisionCurrent reports whether a stored revision and a
// listed revision are the same known revision: both present, both
// nonnegative, and equal. 0 is a legitimate known revision; an absent or
// negative value on either side is unknown and never matches.
func annotationIdentityRevisionCurrent(stored, listed *int64) bool {
	if !annotationIdentityRevisionKnown(stored) || !annotationIdentityRevisionKnown(listed) {
		return false
	}
	return *stored == *listed
}

// annotationIdentityRevisionKnown reports whether a revision is a known value:
// present and nonnegative. An absent or negative revision is unknown.
func annotationIdentityRevisionKnown(revision *int64) bool {
	return revision != nil && *revision >= 0
}

// annotationIdentityConfirmed reports whether a stored manifest's annotation
// authors are confirmed for the listed revision at nowMillis without a fresh
// read: the stored and listed revisions are the same known revision, and the
// read that last wrote or confirmed the authors is recorded and younger than
// defaults.PullAnnotationIdentityConfirmationMaxAge. An unrecorded read, an
// expired one, or one stamped after nowMillis (the clock moved back) confirms
// nothing, so the caller re-reads.
func annotationIdentityConfirmed(manifest PullManifest, listedRevision *int64, nowMillis int64) bool {
	if !annotationIdentityRevisionCurrent(manifest.AnnotationIdentityRevision, listedRevision) {
		return false
	}
	if manifest.AnnotationsConfirmedAt <= 0 {
		return false
	}
	age := nowMillis - manifest.AnnotationsConfirmedAt
	return age >= 0 && age < defaults.PullAnnotationIdentityConfirmationMaxAge.Milliseconds()
}

// annotationsConfirmUnchanged reports whether a fresh annotation read shows
// exactly the stored provenance: the same annotations by content hash, each
// with the same author, in both directions. Only then may a metadata-only
// update advance the manifest's revision and confirmation time; an extra or a
// missing annotation is left to the annotation currency rules and confirms
// nothing.
func annotationsConfirmUnchanged(stored, fresh []ManifestAnnotation) bool {
	if len(stored) != len(fresh) {
		return false
	}
	remaining := make(map[ManifestAnnotation]int, len(stored))
	for _, a := range stored {
		remaining[a]++
	}
	for _, a := range fresh {
		if remaining[a] == 0 {
			return false
		}
		remaining[a]--
	}
	return true
}

// HeldIdentityCurrent reports whether a stored pull's manifest still shows the
// listed transcript's people as the village shows them, so a bulk pull may
// skip it without the pipeline. It is false when the manifest cannot be read
// or when the listed owner differs from the stored one. When the manifest
// names no profile annotation author, an unchanged owner is enough. When it
// names one, the stored annotation identity must be confirmed at nowMillis:
// the stored and listed revisions must both be present, nonnegative and equal,
// and the read that last wrote or confirmed the authors must be younger than
// defaults.PullAnnotationIdentityConfirmationMaxAge. Anything else (an absent
// revision on either side, an older manifest, an expired confirmation) fails
// closed to a fresh pipeline pull.
func HeldIdentityCurrent(manifestBytes []byte, listed schema.PullTranscriptInfo, nowMillis int64) bool {
	var manifest PullManifest
	if json.Unmarshal(manifestBytes, &manifest) != nil {
		return false
	}
	if storedOwnerChanged(manifest, village.PublicOwnerForReader(listed.Owner)) {
		return false
	}
	if !storedHasProfileAuthor(manifest) {
		return true
	}
	return annotationIdentityConfirmed(manifest, listed.AnnotationIdentityRevision, nowMillis)
}

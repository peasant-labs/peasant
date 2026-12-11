package api

import (
	_ "embed"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/peasant-labs/peasant/internal/testutil"
	"github.com/peasant-labs/schema"
)

// memberScopeKeysFixture names the scope key fixture once, for the embed and
// for every message that points at it.
const memberScopeKeysFixture = "testdata/member_scope_keys.yaml"

//go:embed testdata/member_scope_keys.yaml
var memberScopeKeysYAML []byte

type memberScopeKeyRecord struct {
	GroupID     string `yaml:"groupId"`
	Route       string `yaml:"route"`
	SearchQuery string `yaml:"searchQuery"`
	SearchLimit int    `yaml:"searchLimit"`
	ProjectHash string `yaml:"projectHash"`
	Revision    string `yaml:"revision"`
}

func (r memberScopeKeyRecord) record(t *testing.T) memberScopeRecord {
	t.Helper()
	variant := GroupedRouteVariant(r.Route)
	if !variant.IsValid() {
		t.Fatalf("route %q is outside the grouped route set", r.Route)
	}
	return memberScopeRecord{
		GroupID: r.GroupID,
		Filters: GroupedFilters{
			Variant:     variant,
			SearchQuery: r.SearchQuery,
			SearchLimit: r.SearchLimit,
			ProjectHash: schema.ProjectHash(r.ProjectHash),
		},
		BrowsingRevision: r.Revision,
	}
}

// TestMemberScopeReuseKeysOnTheWholeRecord issues two records per fixture case
// and expects one shared scope exactly when the records are equal. Every field
// of the record must differ in at least one case, so the cache cannot key on
// fewer fields than the member route replays.
func TestMemberScopeReuseKeysOnTheWholeRecord(t *testing.T) {
	var fixture struct {
		RequiredNames []string `yaml:"requiredNames"`
		Cases         []struct {
			Name   string               `yaml:"name"`
			First  memberScopeKeyRecord `yaml:"first"`
			Second memberScopeKeyRecord `yaml:"second"`
		} `yaml:"cases"`
	}
	if err := testutil.DecodeNamedFixtureYAML(memberScopeKeysYAML, &fixture); err != nil {
		t.Fatalf("decode %s: %v", memberScopeKeysFixture, err)
	}
	varied := map[string]bool{}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			first, second := tc.First.record(t), tc.Second.record(t)
			for _, field := range memberScopeRecordFieldsThatDiffer(reflect.ValueOf(first), reflect.ValueOf(second), "") {
				varied[field] = true
			}
			cache := newMemberScopeCache(time.Hour, 8)
			firstScope, err := cache.issue(first)
			if err != nil {
				t.Fatal(err)
			}
			secondScope, err := cache.issue(second)
			if err != nil {
				t.Fatal(err)
			}
			if equal := first == second; (firstScope == secondScope) != equal {
				t.Fatalf("records equal = %v but scopes %s and %s; two reads must share a scope exactly when the member route would replay the same record", equal, firstScope, secondScope)
			}
			got, live := cache.lookup(secondScope)
			if !live || got != second {
				t.Fatalf("the second scope resolves to %+v (live=%v), want %+v", got, live, second)
			}
		})
	}
	var missing []string
	for _, field := range memberScopeRecordFields(reflect.TypeOf(memberScopeRecord{}), "") {
		if !varied[field] {
			missing = append(missing, field)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("%s varies no case on record fields %v; add a case whose two records differ in each, so the reuse key is shown to include it", memberScopeKeysFixture, missing)
	}
}

// memberScopeRecordFields lists the leaf field paths of a record type.
func memberScopeRecordFields(typ reflect.Type, prefix string) []string {
	var fields []string
	for i := range typ.NumField() {
		field := typ.Field(i)
		path := prefix + field.Name
		if field.Type.Kind() == reflect.Struct {
			fields = append(fields, memberScopeRecordFields(field.Type, path+".")...)
			continue
		}
		fields = append(fields, path)
	}
	return fields
}

// memberScopeRecordFieldsThatDiffer lists the leaf field paths whose values
// differ between two records.
func memberScopeRecordFieldsThatDiffer(a, b reflect.Value, prefix string) []string {
	var fields []string
	for i := range a.NumField() {
		path := prefix + a.Type().Field(i).Name
		if a.Field(i).Kind() == reflect.Struct {
			fields = append(fields, memberScopeRecordFieldsThatDiffer(a.Field(i), b.Field(i), path+".")...)
			continue
		}
		if !a.Field(i).Equal(b.Field(i)) {
			fields = append(fields, path)
		}
	}
	return fields
}

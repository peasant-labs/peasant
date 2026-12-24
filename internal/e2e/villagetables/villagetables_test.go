//go:build e2e

package villagetables

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peasant-labs/peasant/internal/defaults"
	regexp "github.com/wasilibs/go-re2"
)

var (
	sqlComment  = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)
	tableChange = regexp.MustCompile(`(?i)\b(CREATE|DROP)\s+TABLE\s+(?:IF\s+(?:NOT\s+)?EXISTS\s+)?(?:public\.)?"?(\w+)`)
	tableRename = regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+[^;]*\bRENAME\s+TO\b`)
)

// TestEveryVillageTableIsClassified reads the tables off the pinned Village's
// migrations. `make e2e-village-tables` runs it on every pull request, so a pin
// that brings a new table fails there and not in a release's refresh.
func TestEveryVillageTableIsClassified(t *testing.T) {
	repo := os.Getenv(defaults.EnvVillageRepo.String())
	if repo == "" {
		t.Skipf("%s is not set to a Village checkout", defaults.EnvVillageRepo)
	}
	files, err := filepath.Glob(filepath.Join(repo, "backend", "internal", "database", "migrations", "*.up.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no Village migrations under %s (err %v)", repo, err)
	}
	slices.Sort(files)
	tables := map[string]bool{MigrationVersions: true}
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		sql := sqlComment.ReplaceAllString(string(body), "")
		if tableRename.MatchString(sql) {
			t.Fatalf("%s renames a table, which this test does not follow; teach it to", filepath.Base(file))
		}
		for _, change := range tableChange.FindAllStringSubmatch(sql, -1) {
			if strings.EqualFold(change[1], "CREATE") {
				tables[change[2]] = true
			} else {
				delete(tables, change[2])
			}
		}
	}
	classified := map[string]bool{}
	for _, name := range slices.Concat(Mutable, Preserved) {
		if classified[name] {
			t.Errorf("%s is classified twice", name)
		}
		classified[name] = true
		if !tables[name] {
			t.Errorf("%s is classified, and the pinned Village has no such table; remove it", name)
		}
	}
	for name := range tables {
		if !classified[name] {
			t.Errorf("the pinned Village has the table %s; add it to Mutable, or to Preserved if a migration fills it", name)
		}
	}
}

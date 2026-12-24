//go:build cgo

package codegraph

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	tree_sitter "github.com/tree-sitter/go-tree-sitter"
	tree_sitter_ts "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

// parsedTSImports reads the same specifiers as tsImports with the tree-sitter
// grammar. It reports false when the grammar finds a syntax error, because the
// imports of such a file are then a guess.
func parsedTSImports(t testing.TB, tsx bool, src []byte) ([]string, bool) {
	t.Helper()
	language := tree_sitter.NewLanguage(tree_sitter_ts.LanguageTypescript())
	if tsx {
		language = tree_sitter.NewLanguage(tree_sitter_ts.LanguageTSX())
	}
	parser := tree_sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(language); err != nil {
		t.Fatalf("set the grammar: %v", err)
	}
	query, queryErr := tree_sitter.NewQuery(language, `(import_statement source: (string) @path)
(export_statement source: (string) @path)`)
	if queryErr != nil {
		t.Fatalf("compile the import query: %s", queryErr.Error())
	}
	defer query.Close()
	tree := parser.Parse(src, nil)
	if tree == nil {
		t.Fatal("tree-sitter returned no tree")
	}
	defer tree.Close()
	cursor := tree_sitter.NewQueryCursor()
	defer cursor.Close()
	var out []string
	matches := cursor.Matches(query, tree.RootNode(), src)
	for match := matches.Next(); match != nil; match = matches.Next() {
		for _, node := range match.NodesForCaptureIndex(0) {
			quoted := node.Utf8Text(src)
			if specifier := quoted[1 : len(quoted)-1]; specifier != "" {
				out = append(out, specifier)
			}
		}
	}
	return out, !tree.RootNode().HasError()
}

// TestTSImportsMatchesTheParser compares tsImports with the tree-sitter grammar
// on the fixture cases and on this repository's own web sources.
func TestTSImportsMatchesTheParser(t *testing.T) {
	for _, c := range loadTSImportsCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			parsed, _ := parsedTSImports(t, c.TSX, []byte(c.Source))
			if same := slices.Equal(tsImports([]byte(c.Source)), parsed); same == (c.ParserDiffers != "") {
				t.Errorf("the parser reads %q and the case expects %q; parser_differs is %q", parsed, c.Imports, c.ParserDiffers)
			}
		})
	}

	const root = "../../web/src"
	compared := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || languageForFile(path) != LanguageTypeScript {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		parsed, clean := parsedTSImports(t, filepath.Ext(path) == tsxExt, src)
		if !clean {
			return nil
		}
		compared++
		if got := tsImports(src); !slices.Equal(got, parsed) {
			t.Errorf("%s: imports = %q, and the parser reads %q", path, got, parsed)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if compared == 0 {
		t.Fatalf("no TypeScript file under %s was compared", root)
	}
}

package main

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// #60: Unraid's Community Apps reads every .xml file in the repository as
// a template, and lists each one it cannot read as a problem with the
// app. Captured camera documents keep the .bcxml extension instead.
func TestTheOnlyXMLFilesAreUnraidTemplates(t *testing.T) {
	root := filepath.Join("..", "..")
	allowed := map[string]bool{"ca_profile.xml": true, "contrib/unraid/reostream.xml": true}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".") && path != root {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(path), ".xml") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if !allowed[filepath.ToSlash(rel)] {
			t.Errorf("%s: Community Apps would read it as a template; give it another extension", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

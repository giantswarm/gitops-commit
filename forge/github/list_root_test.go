package github

import (
	"net/http"
	"slices"
	"testing"
)

func TestListFilesAtRepositoryRoot(t *testing.T) {
	const nestedPath = "nested/object.yaml"
	mux, remote := server(t)
	mux.HandleFunc("/api/v3/repos/acme/management-clusters/git/trees/main", func(writer http.ResponseWriter, _ *http.Request) {
		writeJSON(t, writer, map[string]any{shaKey: treeSHA, treeKey: []map[string]any{
			{pathKey: "root.yaml", typeKey: blobType},
			{pathKey: "nested", typeKey: treeKey},
			{pathKey: nestedPath, typeKey: blobType},
			{pathKey: "nested-sibling/other.yaml", typeKey: blobType},
		}})
	})
	for _, testCase := range []struct {
		directory string
		want      []string
	}{
		{"", []string{"nested-sibling/other.yaml", nestedPath, "root.yaml"}},
		{"nested", []string{nestedPath}},
		{"missing", nil},
	} {
		t.Run("directory="+testCase.directory, func(t *testing.T) {
			got, err := remote.ListFiles(t.Context(), repoA, mainBranch, testCase.directory)
			if err != nil || !slices.Equal(got, testCase.want) {
				t.Fatalf("ListFiles(%q) = %q, %v; want %q", testCase.directory, got, err, testCase.want)
			}
		})
	}
}

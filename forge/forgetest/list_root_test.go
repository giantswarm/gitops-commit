package forgetest

import (
	"slices"
	"testing"
)

func TestListFilesAtRepositoryRoot(t *testing.T) {
	const nestedPath = "nested/object.yaml"
	remote := NewRemote()
	remote.AddBranch(repoA, mainBranch, map[string][]byte{
		"root.yaml":                 []byte("root"),
		nestedPath:                  []byte("nested"),
		"nested-sibling/other.yaml": []byte("other"),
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

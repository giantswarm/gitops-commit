package describe

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestObject(t *testing.T) {
	obj := &unstructured.Unstructured{}
	obj.SetKind("Namespace")
	obj.SetName("team")
	require.Equal(t, "Namespace team", Object(obj))
	obj.SetKind("ConfigMap")
	obj.SetNamespace("team")
	obj.SetName("settings")
	require.Equal(t, "ConfigMap team/settings", Object(obj))
}

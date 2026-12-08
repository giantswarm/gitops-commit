package commit_test

import (
	"context"
	"flag"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/giantswarm/gitops-commit/commit"
	"github.com/giantswarm/gitops-commit/dryrun"
	"github.com/giantswarm/gitops-commit/manifest"
)

const (
	editorAccount = "editor"
	nobodyAccount = "nobody"
)

// apiServer is a real kube-apiserver with RBAC where editorAccount may write
// ConfigMaps in the namespace team and nobodyAccount may not; nil when
// envtest cannot run.
var apiServer *envtestServer

type envtestServer struct {
	admin  *rest.Config
	tokens map[string]string
}

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() || os.Getenv("KUBEBUILDER_ASSETS") == "" {
		os.Exit(m.Run())
	}
	environment := &envtest.Environment{}
	environment.ControlPlane.GetAPIServer().Configure().Set("advertise-address", "192.0.2.1")
	admin, err := environment.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "start envtest: %v\n", err)
		os.Exit(1)
	}
	apiServer, err = provision(context.Background(), admin)
	code := 1
	if err != nil {
		fmt.Fprintf(os.Stderr, "provision envtest: %v\n", err)
	} else {
		code = m.Run()
	}
	if err := environment.Stop(); err != nil {
		fmt.Fprintf(os.Stderr, "stop envtest: %v\n", err)
		code = 1
	}
	os.Exit(code)
}

func provision(ctx context.Context, admin *rest.Config) (*envtestServer, error) {
	client, err := kubernetes.NewForConfig(admin)
	if err != nil {
		return nil, err
	}
	if _, err := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: team}}, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	if _, err := client.CoreV1().ConfigMaps(team).Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: settings}, Data: map[string]string{mode: "old"}}, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	rules := []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get", "create", "update", "patch", "delete"}}}
	if _, err := client.RbacV1().Roles(team).Create(ctx, &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: "configmap-writer"}, Rules: rules}, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: editorAccount},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: "configmap-writer"},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: editorAccount, Namespace: team}},
	}
	if _, err := client.RbacV1().RoleBindings(team).Create(ctx, binding, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	s := &envtestServer{admin: admin, tokens: map[string]string{}}
	for _, name := range []string{editorAccount, nobodyAccount} {
		if _, err := client.CoreV1().ServiceAccounts(team).Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{}); err != nil {
			return nil, err
		}
		expiration := int64(time.Hour / time.Second)
		request, err := client.CoreV1().ServiceAccounts(team).CreateToken(ctx, name, &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &expiration}}, metav1.CreateOptions{})
		if err != nil {
			return nil, err
		}
		s.tokens[name] = request.Status.Token
	}
	return s, s.waitForRBAC(ctx)
}

// waitForRBAC waits until the editor's RoleBinding is in force.
func (s *envtestServer) waitForRBAC(ctx context.Context) error {
	client, mapper, err := s.caller(editorAccount)
	if err != nil {
		return err
	}
	probe := manifest.Change{Apply: []*unstructured.Unstructured{configMap("probe", nil)}}
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := (dryrun.Checker{Client: client, Mapper: mapper, FieldManager: writer}).Check(ctx, probe)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("RBAC not in force: %w", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// caller returns a dynamic client and REST mapper that authenticate as the
// ServiceAccount name, without the admin's credentials.
func (s *envtestServer) caller(name string) (dynamic.Interface, meta.RESTMapper, error) {
	config := rest.AnonymousClientConfig(s.admin)
	config.BearerToken = s.tokens[name]
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, nil, err
	}
	discovery, err := kubernetes.NewForConfig(s.admin)
	if err != nil {
		return nil, nil, err
	}
	return client, restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(discovery.Discovery())), nil
}

func TestEnvtestCommitDryRunsAsTheCaller(t *testing.T) {
	if apiServer == nil {
		t.Skip("envtest needs KUBEBUILDER_ASSETS and does not run with -short")
	}
	for _, tc := range []struct {
		name    string
		caller  string
		request commit.Request
		refused bool
	}{
		{name: "an edit the caller may make", caller: editorAccount, request: edit("new")},
		{name: "a removal the caller may make", caller: editorAccount, request: remove(settings)},
		{name: "an edit RBAC refuses", caller: nobodyAccount, request: edit("new"), refused: true},
		{name: "a removal RBAC refuses", caller: nobodyAccount, request: remove(settings), refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, mapper, err := apiServer.caller(tc.caller)
			require.NoError(t, err)
			remote, _ := fixture(t, resolver{objects: map[string]outcome{settings: applied()}}, nil)
			c, err := commit.New(commit.Config{Resolver: resolver{objects: map[string]outcome{settings: applied()}}, Cluster: dryrun.Checker{Client: client, Mapper: mapper, FieldManager: writer}, Forge: remote})
			require.NoError(t, err)
			result, err := c.Commit(t.Context(), tc.request)
			if !tc.refused {
				require.NoError(t, err)
				require.NotZero(t, result.PullRequest.Number)
				return
			}
			requireReason(t, err, metav1.StatusReasonForbidden)
			require.ErrorIs(t, err, dryrun.ErrRefused)
			require.Empty(t, remote.PullRequests())
		})
	}

	admin, err := kubernetes.NewForConfig(apiServer.admin)
	require.NoError(t, err)
	live, err := admin.CoreV1().ConfigMaps(team).Get(t.Context(), settings, metav1.GetOptions{})
	require.NoError(t, err, "the dry run deleted the ConfigMap")
	require.Equal(t, "old", live.Data[mode], "the dry run changed the ConfigMap")
	_, err = admin.CoreV1().ConfigMaps(team).Get(t.Context(), "probe", metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "the dry run created a ConfigMap")
}

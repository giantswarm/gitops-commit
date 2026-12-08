package dryrun

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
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

	"github.com/giantswarm/gitops-commit/manifest"
)

const (
	editorAccount     = "editor"
	adminAccount      = "admin"
	nobodyAccount     = "nobody"
	blockedKeyPolicy  = "no-blocked-key"
	existingConfigMap = "settings"
	newNamespace      = "arriving"
	blockedKey        = "blocked"
)

// cluster is a real kube-apiserver with RBAC and a ValidatingAdmissionPolicy
// that refuses ConfigMaps holding the key blockedKey. It is nil when envtest
// cannot run.
var cluster *envtestCluster

type envtestCluster struct {
	admin *rest.Config
	// editorAccount may write ConfigMaps in teamNamespace, adminAccount in
	// every namespace, nobodyAccount nowhere.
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
	cluster, err = provision(context.Background(), admin)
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

func provision(ctx context.Context, admin *rest.Config) (*envtestCluster, error) {
	client, err := kubernetes.NewForConfig(admin)
	if err != nil {
		return nil, err
	}
	if _, err := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: teamNamespace}}, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	if _, err := client.CoreV1().ConfigMaps(teamNamespace).Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: existingConfigMap}}, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	writeConfigMaps := []rbacv1.PolicyRule{{
		APIGroups: []string{""}, Resources: []string{configMapsRes},
		Verbs: []string{"get", "create", "update", "patch", "delete"},
	}}
	if _, err := client.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "configmap-writer"}, Rules: writeConfigMaps}, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	roleRef := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "configmap-writer"}
	subject := func(name string) []rbacv1.Subject {
		return []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: name, Namespace: teamNamespace}}
	}
	if _, err := client.RbacV1().RoleBindings(teamNamespace).Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: editorAccount}, RoleRef: roleRef, Subjects: subject(editorAccount)}, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	if _, err := client.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: adminAccount}, RoleRef: roleRef, Subjects: subject(adminAccount)}, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	deny := admissionregistrationv1.Deny
	if _, err := client.AdmissionregistrationV1().ValidatingAdmissionPolicies().Create(ctx, &admissionregistrationv1.ValidatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: blockedKeyPolicy},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{
			MatchConstraints: &admissionregistrationv1.MatchResources{ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{
				RuleWithOperations: admissionregistrationv1.RuleWithOperations{
					Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update},
					Rule:       admissionregistrationv1.Rule{APIGroups: []string{""}, APIVersions: []string{"v1"}, Resources: []string{configMapsRes}},
				},
			}}},
			Validations: []admissionregistrationv1.Validation{{Expression: "!has(object.data) || !('" + blockedKey + "' in object.data)", Message: "the key " + blockedKey + " is not allowed"}},
		},
	}, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	if _, err := client.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Create(ctx, &admissionregistrationv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: blockedKeyPolicy},
		Spec:       admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{PolicyName: blockedKeyPolicy, ValidationActions: []admissionregistrationv1.ValidationAction{deny}},
	}, metav1.CreateOptions{}); err != nil {
		return nil, err
	}
	c := &envtestCluster{admin: admin, tokens: map[string]string{}}
	for _, name := range []string{editorAccount, adminAccount, nobodyAccount} {
		if _, err := client.CoreV1().ServiceAccounts(teamNamespace).Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{}); err != nil {
			return nil, err
		}
		expiration := int64(time.Hour / time.Second)
		request, err := client.CoreV1().ServiceAccounts(teamNamespace).CreateToken(ctx, name, &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &expiration}}, metav1.CreateOptions{})
		if err != nil {
			return nil, err
		}
		c.tokens[name] = request.Status.Token
	}
	return c, c.waitForPolicies(ctx)
}

// waitForPolicies waits until RBAC and the admission policy are in force, so
// tests do not race their informers.
func (c *envtestCluster) waitForPolicies(ctx context.Context) error {
	client, mapper, err := c.person(editorAccount)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		granted := (Checker{Client: client, Mapper: mapper, FieldManager: fieldManager}).Check(ctx, manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{configMap(teamNamespace, "probe", "")}})
		blocked := (Checker{Client: client, Mapper: mapper, FieldManager: fieldManager}).Check(ctx, manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{configMap(teamNamespace, "probe", blockedKey)}})
		if granted == nil && errors.Is(blocked, ErrRefused) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("policies not in force: granted %v, blocked %v", granted, blocked)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// person returns a dynamic client and REST mapper that authenticate as the
// ServiceAccount name, without the admin's credentials.
func (c *envtestCluster) person(name string) (dynamic.Interface, meta.RESTMapper, error) {
	config := rest.AnonymousClientConfig(c.admin)
	config.BearerToken = c.tokens[name]
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, nil, err
	}
	discovery, err := kubernetes.NewForConfig(c.admin)
	if err != nil {
		return nil, nil, err
	}
	return client, restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(discovery.Discovery())), nil
}

func configMap(namespace, name, key string) *unstructured.Unstructured {
	obj := object("ConfigMap", namespace, name)
	if key != "" {
		obj.Object["data"] = map[string]any{key: "value"}
	}
	return obj
}

func TestEnvtestCheck(t *testing.T) {
	if cluster == nil {
		t.Skip("envtest needs KUBEBUILDER_ASSETS and does not run with -short")
	}
	for _, test := range []struct {
		name       string
		person     string
		change     manifest.Change
		refused    bool
		incomplete bool
	}{
		{name: "create granted", person: editorAccount, change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{configMap(teamNamespace, "new", "allowed")}}},
		{name: "update granted", person: editorAccount, change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{configMap(teamNamespace, existingConfigMap, "allowed")}}},
		{name: "prune granted", person: editorAccount, change: manifest.Change{Prune: true, Remove: []*unstructured.Unstructured{configMap(teamNamespace, existingConfigMap, "")}}},
		{name: "prune of an object already gone", person: editorAccount, change: manifest.Change{Prune: true, Remove: []*unstructured.Unstructured{configMap(teamNamespace, "gone", "")}}},
		{name: "refused by RBAC", person: nobodyAccount, change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{configMap(teamNamespace, "new", "")}}, refused: true},
		{name: "prune refused by RBAC", person: nobodyAccount, change: manifest.Change{Prune: true, Remove: []*unstructured.Unstructured{configMap(teamNamespace, existingConfigMap, "")}}, refused: true},
		{name: "refused by admission", person: editorAccount, change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{configMap(teamNamespace, "new", blockedKey)}}, refused: true},
		{name: "missing namespace cannot validate admission", person: adminAccount, change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{configMap(newNamespace, "new", blockedKey)}}, incomplete: true},
		{name: "namespace arriving, rights in another namespace", person: editorAccount, change: manifest.Change{Prune: true, Apply: []*unstructured.Unstructured{configMap(newNamespace, "new", "")}}, refused: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, mapper, err := cluster.person(test.person)
			if err != nil {
				t.Fatal(err)
			}
			err = (Checker{Client: client, Mapper: mapper, FieldManager: fieldManager}).Check(t.Context(), test.change)
			switch {
			case test.incomplete && !apierrors.IsNotFound(err):
				t.Fatalf("Check: %v, want missing namespace", err)
			case test.refused && !errors.Is(err, ErrRefused):
				t.Fatalf("Check: %v, want ErrRefused", err)
			case !test.refused && !test.incomplete && err != nil:
				t.Fatalf("Check: %v, want nil", err)
			}
		})
	}

	admin, err := kubernetes.NewForConfig(cluster.admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.CoreV1().ConfigMaps(teamNamespace).Get(t.Context(), existingConfigMap, metav1.GetOptions{}); err != nil {
		t.Errorf("the dry-run prune deleted the ConfigMap: %v", err)
	}
	if _, err := admin.CoreV1().ConfigMaps(teamNamespace).Get(t.Context(), "new", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the dry-run apply created a ConfigMap: %v", err)
	}
}

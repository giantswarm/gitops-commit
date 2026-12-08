package layout

import (
	"bytes"
	"errors"
	"maps"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/provenance"
	"github.com/giantswarm/gitops-commit/target"
	"github.com/giantswarm/gitops-commit/target/flux"
)

const (
	orgFile       = "management-clusters/mc1/organizations/acme/acme.yaml"
	wcsKust       = "management-clusters/mc1/organizations/acme/workload-clusters/kustomization.yaml"
	clusterKust   = "management-clusters/mc1/organizations/acme/workload-clusters/wc1.yaml"
	clusterDir    = "management-clusters/mc1/organizations/acme/workload-clusters/wc1"
	clusterObj    = clusterDir + "/wc1.yaml"
	clusterSecret = clusterDir + "/wc1-secret.enc.yaml"
	clusterOwn    = clusterDir + "/kustomization.yaml"
	clusterPool   = clusterDir + "/cluster-manager/pool.yaml"
	fleetName     = "fleet"
	ownerName     = "flux"
	mc1           = "mc1"
	wc1           = "wc1"
	fluxNamespace = "default"
	sopsKeysName  = "sops-gpg-master"
	otherKust     = "# the org's clusters\napiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - other.yaml # kept\n"
)

// owner is the target of the Organization in a gitops-template repository:
// the management cluster's Kustomization reconciles its organizations.
func owner(prune bool) target.Target {
	ks := controllerObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization")
	ks.Object["spec"] = map[string]any{
		"path":               "./management-clusters/mc1",
		"sourceRef":          map[string]any{"kind": flux.KindGitRepository, "name": fleetName},
		"serviceAccountName": "automation", "interval": "1m", "timeout": "2m", "prune": prune,
		"decryption": map[string]any{"provider": "sops", "secretRef": map[string]any{"name": sopsKeysName}},
	}
	return target.Target{
		Location:   provenance.Location{Repository: provenance.Repository{Owner: acme, Name: fleetName}, Branch: mainBranch, Directory: "management-clusters/mc1"},
		Controller: target.Controller{Object: ks, Prunes: prune},
	}
}

// controllerObject is the Organization's controller object of kind.
func controllerObject(apiVersion, kind string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion(apiVersion)
	obj.SetKind(kind)
	obj.SetNamespace(fluxNamespace)
	obj.SetName(ownerName)
	return obj
}

func cluster(t *testing.T, prune bool) Cluster {
	t.Helper()
	c, err := NewCluster(owner(prune), mc1, acme, wc1)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func clusterWrite() map[string][]byte {
	return map[string][]byte{
		clusterObj:    []byte("kind: HelmRelease\nmetadata:\n  name: wc1\n"),
		clusterSecret: []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: wc1\nstringData:\n  values: placeholder\n"),
	}
}

const wantClusterKustomization = `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: mc1-clusters-wc1
  namespace: default
spec:
  decryption:
    provider: sops
    secretRef:
      name: sops-gpg-master
  interval: 1m
  path: ./management-clusters/mc1/organizations/acme/workload-clusters/wc1
  prune: true
  serviceAccountName: automation
  sourceRef:
    kind: GitRepository
    name: fleet
  timeout: 2m
`

func TestBuildCluster(t *testing.T) {
	for _, tc := range []struct {
		name     string
		base     map[string][]byte
		wantKust Action
		wantList string
	}{{
		name:     "workload-clusters/kustomization.yaml exists",
		base:     map[string][]byte{wcsKust: []byte(otherKust)},
		wantKust: Update,
		wantList: "# the org's clusters\napiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - other.yaml # kept\n  - wc1.yaml\n",
	}, {
		name:     "workload-clusters/kustomization.yaml absent",
		base:     map[string][]byte{},
		wantKust: Add,
		wantList: "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - wc1.yaml\n",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			base := maps.Clone(tc.base)
			base[SOPSConfigFile] = sopsYAMLFor(t, "management-clusters/.*secret.*")
			base[orgFile] = []byte("kind: Organization\n")
			fake := seed(t, base)
			plan, err := BuildCluster(t.Context(), fake, cluster(t, true), clusterWrite())
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]Action{clusterObj: Add, clusterSecret: Add, clusterOwn: Add, clusterKust: Add, wcsKust: tc.wantKust}
			if got := actions(plan.Plan); !maps.Equal(got, want) {
				t.Fatalf("actions = %v, want %v", got, want)
			}
			files := plan.Change().Files
			if got := string(files[clusterKust]); got != wantClusterKustomization {
				t.Errorf("cluster Kustomization:\n%s\nwant:\n%s", got, wantClusterKustomization)
			}
			if got := string(files[wcsKust]); got != tc.wantList {
				t.Errorf("workload-clusters/kustomization.yaml:\n%s\nwant:\n%s", got, tc.wantList)
			}
			if got := string(files[clusterOwn]); got != "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - wc1-secret.enc.yaml\n  - wc1.yaml\n" {
				t.Errorf("cluster kustomization.yaml:\n%s", got)
			}
			if enc := files[clusterSecret]; !bytes.Contains(enc, []byte("sops:")) || bytes.Contains(enc, []byte("placeholder")) {
				t.Errorf("secret file not encrypted:\n%s", enc)
			}
			if plan.Kustomization != "default/mc1-clusters-wc1" || !plan.Prune {
				t.Errorf("kustomization = %q, prune = %v", plan.Kustomization, plan.Prune)
			}
			if len(plan.Objects.Apply) != 1 || len(plan.Objects.Remove) != 0 {
				t.Fatalf("objects = %+v, want the cluster's Kustomization applied", plan.Objects)
			}
			ks := plan.Objects.Apply[0]
			if ks.GetKind() != "Kustomization" || ks.GetNamespace() != "default" || ks.GetName() != "mc1-clusters-wc1" {
				t.Errorf("applied object = %s %s/%s", ks.GetKind(), ks.GetNamespace(), ks.GetName())
			}
			if path, _, _ := unstructured.NestedString(ks.Object, "spec", "path"); path != "./"+clusterDir {
				t.Errorf("applied Kustomization builds %q, want the file's ./%s", path, clusterDir)
			}

			// A re-run against the merged files changes nothing.
			merged := maps.Clone(base)
			maps.Copy(merged, files)
			again, err := BuildCluster(t.Context(), seed(t, merged), cluster(t, true), clusterWrite())
			if err != nil {
				t.Fatal(err)
			}
			if again.Changed() {
				t.Errorf("re-run changed %v", actions(again.Plan))
			}
		})
	}
}

func TestRemoveCluster(t *testing.T) {
	base := map[string][]byte{
		orgFile:       []byte("kind: Organization\n"),
		wcsKust:       []byte("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - other.yaml\n  - wc1.yaml\n"),
		clusterKust:   []byte(wantClusterKustomization),
		clusterObj:    []byte("kind: HelmRelease\n"),
		clusterSecret: []byte("sops: encrypted\n"),
		clusterOwn:    []byte("resources: [wc1.yaml, wc1-secret.enc.yaml, cluster-manager]\n"),
		clusterPool:   []byte("kind: HelmRelease\n"),
		"management-clusters/mc1/organizations/acme/workload-clusters/wc10/x.yaml": []byte("kept"),
	}
	for _, tc := range []struct {
		name  string
		prune bool
	}{{"pruning owner", true}, {"non-pruning owner", false}} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := RemoveCluster(t.Context(), seed(t, base), cluster(t, tc.prune))
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]Action{clusterKust: Remove, clusterObj: Remove, clusterSecret: Remove, clusterOwn: Remove, clusterPool: Remove, wcsKust: Update}
			if got := actions(plan.Plan); !maps.Equal(got, want) {
				t.Fatalf("actions = %v, want %v", got, want)
			}
			if got := string(plan.Change().Files[wcsKust]); got != "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - other.yaml\n" {
				t.Errorf("workload-clusters/kustomization.yaml:\n%s", got)
			}
			if plan.Prune != tc.prune || plan.Kustomization != "default/mc1-clusters-wc1" {
				t.Errorf("prune = %v, kustomization = %q", plan.Prune, plan.Kustomization)
			}
			if plan.Objects.Prune != tc.prune || len(plan.Objects.Apply) != 0 || len(plan.Objects.Remove) != 1 {
				t.Fatalf("objects = %+v, want the cluster's Kustomization removed, prune %v", plan.Objects, tc.prune)
			}
			if ks := plan.Objects.Remove[0]; ks.GetAPIVersion() != "kustomize.toolkit.fluxcd.io/v1" || ks.GetKind() != "Kustomization" || ks.GetNamespace() != "default" || ks.GetName() != "mc1-clusters-wc1" {
				t.Errorf("removed object = %s %s %s/%s", ks.GetAPIVersion(), ks.GetKind(), ks.GetNamespace(), ks.GetName())
			}
		})
	}

	t.Run("already removed", func(t *testing.T) {
		plan, err := RemoveCluster(t.Context(), seed(t, map[string][]byte{orgFile: []byte("x")}), cluster(t, true))
		if err != nil || plan.Changed() || len(plan.Objects.Remove) != 0 {
			t.Fatalf("plan = %v, %v", plan, err)
		}
	})
}

func TestClusterRefusals(t *testing.T) {
	notFlux := owner(true)
	notFlux.Controller.Object = controllerObject("argoproj.io/v1alpha1", "Application")
	for _, tc := range []struct {
		name                 string
		owner                target.Target
		inst, org, clusterID string
		want                 error
	}{
		{"owner not applied by a Flux Kustomization", notFlux, mc1, acme, wc1, flux.ErrUnknownObject},
		{"owner without a controller", target.Target{}, mc1, acme, wc1, flux.ErrUnknownObject},
		{"cluster name with a slash", owner(true), mc1, acme, "wc1/x", nil},
		{"empty organization", owner(true), mc1, "", wc1, nil},
		{"installation ..", owner(true), "..", acme, wc1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewCluster(tc.owner, tc.inst, tc.org, tc.clusterID)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("NewCluster error = %v, want %v", err, tc.want)
			}
		})
	}

	withOrg := map[string][]byte{orgFile: []byte("kind: Organization\n")}
	for _, tc := range []struct {
		name  string
		base  map[string][]byte
		write map[string][]byte
		want  error
	}{
		{"root without the organization's directory", map[string][]byte{"management-clusters/mc1/organizations/other/other.yaml": []byte("x")}, clusterWrite(), ErrNoOrganization},
		{"no object files", withOrg, nil, nil},
		{"object outside the cluster's directory", withOrg, map[string][]byte{clusterKust: []byte("x")}, nil},
		{"object named kustomization.yaml", withOrg, map[string][]byte{clusterOwn: []byte("x")}, nil},
		{"secret without .sops.yaml", withOrg, clusterWrite(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildCluster(t.Context(), seed(t, tc.base), cluster(t, true), tc.write)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("BuildCluster error = %v, want %v", err, tc.want)
			}
		})
	}

	t.Run("organization's directory named in the refusal", func(t *testing.T) {
		_, err := BuildCluster(t.Context(), seed(t, nil), cluster(t, true), clusterWrite())
		if err == nil || !bytes.Contains([]byte(err.Error()), []byte("management-clusters/mc1/organizations/acme/")) {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("read errors are returned as they are", func(t *testing.T) {
		fake := seed(t, withOrg)
		fake.Fail[forge.OpListFiles] = &forge.AuthError{Op: forge.OpListFiles, Status: 401}
		if _, err := BuildCluster(t.Context(), fake, cluster(t, true), clusterWrite()); !errors.Is(err, forge.ErrAuth) {
			t.Fatalf("BuildCluster error = %v, want ErrAuth", err)
		}
		if _, err := RemoveCluster(t.Context(), fake, cluster(t, true)); !errors.Is(err, forge.ErrAuth) {
			t.Fatalf("RemoveCluster error = %v, want ErrAuth", err)
		}
	})
}

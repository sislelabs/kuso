package kube

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// clusterLists are the places that decode every CR of a kind. A request must
// not: 20 at once took 1 GB and killed the server (S4-01). Each entry is a
// background loop that runs one at a time, or says why it is bounded.
var clusterLists = map[string]string{
	"activator/activator.go:New":                              "the activator, not the server",
	"addons/boot_heal.go:HealCloneSourceAnnotations":          "boot",
	"addons/boot_heal.go:HealInstanceConnHosts":               "boot",
	"addons/collation.go:checkCollations":                     "leader loop",
	"addons/instance_overview.go:readInstanceOverview":        "cached a minute, one at a time",
	"alerts/episodic.go:listEnvs":                             "leader loop",
	"alerts/workload.go:buildsForEnv":                         "leader loop",
	"alerts/workload.go:evalDeployFailed":                     "leader loop",
	"backuphealth/backuphealth.go:ComputeAddons":              "one shared snapshot",
	"backuphealth/pitr.go:applyPITR":                          "one shared snapshot",
	"backuphealth/volumes.go:ComputeServiceVolumes":           "one shared snapshot",
	"builds/cleanup.go:SweepImagesPastWindow":                 "leader loop",
	"builds/cleanup.go:SweepOrphanHelmReleases":               "leader loop",
	"builds/promotion_view.go:LiveBuildNames":                 "daily prune",
	"builds/registry_orphans.go:liveList":                     "daily sweep",
	"deps/worker.go:listCRs":                                  "leader loop",
	"envisolation/sync.go:SyncAll":                            "leader loop",
	"health/reconcile.go:listSubjects":                        "leader loop, at most every 5 minutes",
	"http/handlers/backups_owner.go:ClaimLegacyBackupOwners":  "boot",
	"http/handlers/fleet_cache.go:listFleetEnvs":              "one shared snapshot",
	"http/handlers/fleet_cache.go:listFleetCRs":               "one shared snapshot",
	"http/handlers/fleet_domains_status.go:buildFleetDomains": "one shared snapshot",
	"http/handlers/restore_tests.go:sweep":                    "leader loop, once a night",
	"http/notification_live.go:computeLiveNotificationScopes": "memoised, one at a time",
	"imagerelease/watcher.go:reconcileOnce":                   "leader loop",
	"instancepg/instancepg.go:listConsumers":                  "gates disabling the shared server: must not miss a consumer",
	"logship/requests.go:newRequestLog":                       "leader loop",
	"pgupgrade/pgupgrade.go:Tick":                             "leader loop",
	"pitr/watcher.go:tick":                                    "leader loop",
	"previewdb/previewdb.go:resumeSeeds":                      "leader loop",
	"projects/envs_ops.go:SweepExpiredPreviews":               "leader loop",
	"projects/projects_ops.go:fetchNsMetrics":                 "metrics-server, one shared read",
	"projects/propagation_pending.go:repairPropagation":       "leader loop",
	"reconcilehealth/reconcilehealth.go:Scan":                 "one shared snapshot",
	"registrybackup/registrybackup.go:Running":                "leader loop, once a run",
	"runs/gc.go:sweepFinishedRuns":                            "leader loop",
	"scaledown/scaledown.go:evaluate":                         "leader loop",
	"secretguard/secretguard.go:SweepNamespace":               "leader loop",
	"trash/recover.go:orphans":                                "leader loop",
	"verdict/kube.go:Envs":                                    "leader loop",
	"volbackup/reconcile.go:envs":                             "leader loop",
	"vulnscan/addonupdate.go:ListAddons":                      "leader loop",
	"vulnscan/inventory.go:Environments":                      "leader loop",
}

var unfiltered = []string{"ListKusoServices", "ListKusoEnvironments", "ListKusoAddons", "ListKusoBuilds", "ListKusoCrons", "ListKusoRuns"}

// TestNoRequestPathListsTheCluster fails on a list of a kind's every CR that
// clusterLists doesn't name. Use the ListProject…, …ByLabels or …Filtered
// lists of one project, or EachCR / EachLive to look without decoding.
func TestNoRequestPathListsTheCluster(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file := filepath.ToSlash(strings.TrimPrefix(path, "../"))
		if strings.HasPrefix(file, "kube/") || !strings.Contains(file, "/") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || !listsCluster(call) {
					return true
				}
				key := file + ":" + fn.Name.Name
				seen[key] = true
				if clusterLists[key] == "" {
					t.Errorf("%s: %s decodes every CR of a kind; list one project's instead", fset.Position(call.Pos()), fn.Name.Name)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key := range clusterLists {
		if !seen[key] {
			t.Errorf("%s lists nothing any more; drop it from clusterLists", key)
		}
	}
}

func listsCluster(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if slices.Contains(unfiltered, sel.Sel.Name) {
		return true
	}
	last := func() ast.Expr { return call.Args[len(call.Args)-1] }
	if strings.HasPrefix(sel.Sel.Name, "ListKuso") && strings.HasSuffix(sel.Sel.Name, "Live") && len(call.Args) > 0 {
		id, ok := last().(*ast.Ident)
		return ok && id.Name == "nil"
	}
	// <client>.Dynamic.Resource(gvr)[.Namespace(ns)].List(ctx, metav1.ListOptions{})
	if sel.Sel.Name != "List" || len(call.Args) != 2 {
		return false
	}
	if opts, ok := last().(*ast.CompositeLit); !ok || len(opts.Elts) > 0 {
		return false
	}
	kind := ""
	ast.Inspect(sel.X, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Resource" && len(c.Args) == 1 {
			switch a := c.Args[0].(type) {
			case *ast.SelectorExpr:
				kind = a.Sel.Name
			case *ast.Ident:
				kind = a.Name
			}
		}
		return true
	})
	return strings.HasPrefix(kind, "GVR") && kind != "GVRProjects" && kind != "GVRCertificates" || kind == "gvr" || kind == "g"
}

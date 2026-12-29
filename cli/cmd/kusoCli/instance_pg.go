package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// `kuso instance-pg` — manage the cluster-shared Postgres. First-
// class story: one Postgres serves every project that opts in, with
// kuso carving per-project databases inside it.
//
// Two provisioning models:
//   * managed — kuso runs Postgres on this cluster via the kusoaddon
//     chart. `kuso instance-pg provision`.
//   * external — admin points at an off-cluster PG (Neon, RDS,
//     anywhere). `kuso instance-pg external -`.
//
// Once registered, per-project DBs are carved out via
// `kuso project addon connect-instance … --instance pg`.

var instancePGCmd = &cobra.Command{
	Use:     "instance-pg",
	Aliases: []string{"ipg", "cluster-db"},
	Short:   "Manage the cluster-shared Postgres (admin only)",
}

// instancePGStatusResp mirrors the server's Status type. Inline here
// (not imported from server-go) to keep the CLI binary's
// import surface tight — server-go is a separate module.
type instancePGStatusResp struct {
	Mode          string `json:"mode"`
	Phase         string `json:"phase,omitempty"`
	Host          string `json:"host,omitempty"`
	Port          string `json:"port,omitempty"`
	User          string `json:"user,omitempty"`
	Version       string `json:"version,omitempty"`
	Size          string `json:"size,omitempty"`
	HA            bool   `json:"ha,omitempty"`
	StorageSize   string `json:"storageSize,omitempty"`
	ProjectsUsing int    `json:"projectsUsing"`
	LastError     string `json:"lastError,omitempty"`
}

var instancePGStatusCmd = &cobra.Command{
	Use:     "status",
	Args:    cobra.NoArgs,
	Aliases: []string{"get"},
	Short:   "Show cluster Postgres status (mode, phase, consumers)",
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		st, err := readInstancePGStatus()
		if err != nil {
			return err
		}
		if outputFormat == "json" {
			return jsonOut(st)
		}
		printInstancePGStatus(st)
		return nil
	},
}

var (
	provisionSize        string
	provisionVersion     string
	provisionStorageSize string
	provisionReattach    bool
	provisionHA          bool
	provisionWait        bool
)

var instancePGProvisionCmd = &cobra.Command{
	Use:   "provision",
	Args:  cobra.NoArgs,
	Short: "Provision an on-cluster Postgres via the kusoaddon chart",
	Long: `Provisions a Postgres StatefulSet in the kuso namespace using the
existing kusoaddon helm chart. Returns immediately — the helm-
operator installs the chart asynchronously (30-90s). Pass --wait
to block until the PG is Ready and the admin DSN has been
registered into instance-secrets.

Once Ready, per-project DBs are provisioned via:
    kuso project addon connect-instance <project> <name> --instance pg

Refuses when a managed PG already exists or an external DSN is
configured — disable the existing one first. When a data volume from an
earlier managed PG is still there, it also refuses until you pass
--reattach-data (reuses that data; same Postgres major only) or remove
the volume yourself.`,
	Example: `  kuso instance-pg provision
  kuso instance-pg provision --size medium --storage 50Gi --wait
  kuso instance-pg provision --ha`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		req := kusoApi.ProvisionInstancePGRequest{
			Size:         provisionSize,
			HA:           provisionHA,
			Version:      provisionVersion,
			StorageSize:  provisionStorageSize,
			ReattachData: provisionReattach,
		}
		resp, err := api.ProvisionInstancePG(req)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Println("provisioning started — kuso will install Postgres on the cluster")
		if !provisionWait {
			fmt.Println("(use --wait to block until ready, or `kuso instance-pg status` to poll)")
			return nil
		}
		return waitForReady(120 * time.Second)
	},
}

var externalDSNFile string

var instancePGExternalCmd = &cobra.Command{
	Use:   "external [<DSN>|-]",
	Short: "Register an external Postgres by DSN",
	Long: `Validates the DSN by connecting + SELECT 1, then stores it as the
cluster-shared admin DSN. The user must have CREATEDB + CREATEROLE
privileges so kuso can carve per-project databases.

Refuses when an on-cluster managed PG already exists — run
'kuso instance-pg disable' first to switch modes.

Pass - to read the DSN from stdin, or --dsn-file. On the command line it stays
in the shell history and other users of the machine can see it.`,
	Example: `  pass show shared-pg | kuso instance-pg external -
  kuso instance-pg external --dsn-file ./dsn`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		dsn, err := secretArg("the DSN", args, externalDSNFile)
		if err != nil {
			return err
		}
		resp, err := api.ConfigureExternalInstancePG(kusoApi.ConfigureExternalInstancePGRequest{DSN: dsn})
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Println("external Postgres registered — projects can now use kuso project addon connect-instance <project> <name> --instance pg")
		return nil
	},
}

var instancePGDisableYes, instancePGDisablePurge bool

var instancePGDisableCmd = &cobra.Command{
	Use:     "disable",
	Args:    cobra.NoArgs,
	Aliases: []string{"down", "rm"},
	Short:   "Disable the cluster Postgres (refuses while consumers exist)",
	Long: `Tears down whichever mode is active:
  * managed mode  — removes the server from kuso. Its data volumes are
    kept: 'kuso instance-pg provision --reattach-data' brings them back.
    A server made with --ha is put to sleep. --purge-data deletes the
    data for good, also after an earlier plain disable.
  * external mode — just disconnects; the remote PG is untouched.

Refuses with a non-zero exit when any project still has an addon
with spec.useInstanceAddon = "pg". The error lists the offending
projects so you know what to migrate before tearing down.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		prompt := "Disable the cluster Postgres? In managed mode this stops and removes the server; its data volumes are kept."
		confirm := func() error { return confirmDestructive(instancePGDisableYes, prompt) }
		if instancePGDisablePurge {
			confirm = func() error {
				return confirmTypedName(instancePGDisableYes, "instance-pg", "This disables the cluster Postgres and permanently erases every database on a server kuso runs, those kept from deleted addons included.")
			}
		}
		if err := confirm(); err != nil {
			return err
		}
		resp, err := api.DisableInstancePG(instancePGDisablePurge)
		if err := checkRespErr(resp, err); err != nil {
			return err
		}
		fmt.Println("cluster Postgres disabled")
		return nil
	},
}

// readInstancePGStatus is shared by `status` + the --wait poll loop.
func readInstancePGStatus() (*instancePGStatusResp, error) {
	resp, err := api.GetInstancePG()
	if err := checkRespErr(resp, err); err != nil {
		return nil, err
	}
	var st instancePGStatusResp
	if err := json.Unmarshal(resp.Body(), &st); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return &st, nil
}

// printInstancePGStatus renders the status as a tight, scannable
// block. Avoids tablewriter — there's only one row of data, a
// horizontal table just wastes vertical space.
func printInstancePGStatus(st *instancePGStatusResp) {
	switch st.Mode {
	case "none":
		fmt.Println("mode: not configured")
		fmt.Println("→ kuso instance-pg provision       # run Postgres on this cluster")
		fmt.Println("→ kuso instance-pg external -  # DSN on stdin: point at an external Postgres")
		return
	case "managed":
		fmt.Printf("mode:              managed (on-cluster)\n")
		fmt.Printf("phase:             %s\n", st.Phase)
	case "external":
		fmt.Printf("mode:              external\n")
		fmt.Printf("phase:             ready\n")
	}
	if st.Host != "" {
		hostport := st.Host
		if st.Port != "" {
			hostport += ":" + st.Port
		}
		fmt.Printf("host:              %s\n", hostport)
	}
	if st.User != "" {
		fmt.Printf("user:              %s\n", st.User)
	}
	if st.Version != "" {
		fmt.Printf("version:           %s\n", st.Version)
	}
	if st.Size != "" {
		fmt.Printf("size:              %s\n", st.Size)
	}
	if st.StorageSize != "" {
		fmt.Printf("storage:           %s\n", st.StorageSize)
	}
	if st.Mode == "managed" {
		fmt.Printf("ha:                %v\n", st.HA)
	}
	fmt.Printf("projects connected: %d\n", st.ProjectsUsing)
	if st.LastError != "" {
		fmt.Printf("last error:        %s\n", st.LastError)
	}
}

// waitForReady polls /api/instance-pg every 3s until phase=ready,
// the request errors, or `timeout` elapses. Prints a single status
// line per poll so the operator can see progress without spam.
func waitForReady(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	lastPhase := ""
	for time.Now().Before(deadline) {
		st, err := readInstancePGStatus()
		if err != nil {
			return err
		}
		if st.Phase != lastPhase {
			fmt.Fprintf(os.Stderr, "  → phase: %s\n", st.Phase)
			lastPhase = st.Phase
		}
		switch st.Phase {
		case "ready":
			fmt.Println("ready ✓")
			printInstancePGStatus(st)
			return nil
		case "failed":
			if st.LastError != "" {
				return fmt.Errorf("provisioning failed: %s", st.LastError)
			}
			return fmt.Errorf("provisioning failed (see `kuso instance-pg status` for details)")
		}
		time.Sleep(3 * time.Second)
	}
	return fmt.Errorf("timed out waiting for ready after %s; use `kuso instance-pg status` to check", timeout)
}

func init() {
	rootCmd.AddCommand(instancePGCmd)
	instancePGCmd.AddCommand(instancePGStatusCmd)
	instancePGStatusCmd.Flags().StringVarP(&outputFormat, "output", "o", "table", "output format [table, json]")

	instancePGCmd.AddCommand(instancePGProvisionCmd)
	instancePGProvisionCmd.Flags().StringVar(&provisionSize, "size", "", "instance size [small|medium|large]")
	instancePGProvisionCmd.Flags().StringVar(&provisionVersion, "version", "", "Postgres major version (default 16)")
	instancePGProvisionCmd.Flags().StringVar(&provisionStorageSize, "storage", "", "PVC size (default 20Gi)")
	instancePGProvisionCmd.Flags().BoolVar(&provisionHA, "ha", false, "use CloudNativePG with 3 replicas (requires CNPG operator)")
	instancePGProvisionCmd.Flags().BoolVar(&provisionReattach, "reattach-data", false, "reuse the data volume an earlier managed PG left behind (same Postgres major only)")
	instancePGProvisionCmd.Flags().BoolVar(&provisionWait, "wait", false, "block until the Postgres is Ready and the admin DSN is registered")

	instancePGCmd.AddCommand(instancePGExternalCmd)
	instancePGExternalCmd.Flags().StringVar(&externalDSNFile, "dsn-file", "", "read the DSN from this `path`")

	instancePGCmd.AddCommand(instancePGDisableCmd)
	instancePGDisableCmd.Flags().BoolVar(&instancePGDisablePurge, "purge-data", false, "also erase the data of a server kuso runs (irreversible)")
	instancePGDisableCmd.Flags().BoolVarP(&instancePGDisableYes, "yes", "y", false, "skip the confirmation prompt")
}

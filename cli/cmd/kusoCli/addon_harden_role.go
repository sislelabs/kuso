package kusoCli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

var hardenRoleYes, hardenRoleDryRun, hardenRoleUndo bool

type hardenRoleReport struct {
	State   string `json:"state"`
	Changed bool   `json:"changed"`
	Loses   []struct {
		What  string   `json:"what"`
		Names []string `json:"names"`
	} `json:"loses"`
	Blocked string `json:"blocked"`
	Message string `json:"message"`
}

var addonHardenRoleCmd = &cobra.Command{
	Use:   "harden-role <project> <name>",
	Short: "Take the superuser away from the role apps use on an older postgres addon",
	Long: `Postgres addons made before kuso had a separate app role hand every app the
database superuser. SQL injection or a leaked DATABASE_URL can then run
programs in the database pod. This gives such an addon what new ones have: the
app's role owns its data and nothing more, and the superuser gets a password of
its own that no app sees.

It first shows what the app would no longer be able to do. The password and
DATABASE_URL stay the same. The database restarts once. --undo makes the role a
superuser again, without a restart. Take a backup before (kuso addon-backup
run), and try it on a copy of the addon if the list has something your app uses.

Instance admins only. Not for HA, external or shared-server addons, whose app
role never was a superuser.`,
	Example: `  kuso project addon harden-role shop db --dry-run
  kuso project addon harden-role shop db
  kuso project addon harden-role shop db --undo`,
	Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if api == nil {
			return fmt.Errorf("not logged in; run 'kuso login' first")
		}
		call := func(dryRun bool) (hardenRoleReport, error) {
			var rep hardenRoleReport
			resp, err := api.HardenAddonRole(args[0], args[1], dryRun, hardenRoleUndo, args[1])
			if err := checkRespErr(resp, err); err != nil {
				return rep, fmt.Errorf("harden role: %w", err)
			}
			if err := json.Unmarshal(resp.Body(), &rep); err != nil {
				return rep, fmt.Errorf("decode response: %w", err)
			}
			return rep, nil
		}
		plan, err := call(true)
		if err != nil {
			return err
		}
		if len(plan.Loses) > 0 {
			fmt.Fprintln(os.Stderr, "The app would no longer be able to do:")
			for _, l := range plan.Loses {
				fmt.Fprintf(os.Stderr, "  - %s\n", l.What)
				if len(l.Names) > 0 {
					fmt.Fprintf(os.Stderr, "    here: %s\n", strings.Join(l.Names, ", "))
				}
			}
		}
		if plan.Blocked != "" {
			return fmt.Errorf("%s", plan.Message)
		}
		if hardenRoleDryRun {
			fmt.Println(plan.Message)
			return nil
		}
		prompt := fmt.Sprintf("%s/%s: %s. Continue?", args[0], args[1], strings.Replace(plan.Message, "would make", "this makes", 1))
		if err := confirmDestructive(hardenRoleYes, prompt); err != nil {
			return err
		}
		rep, err := call(false)
		if err != nil {
			return err
		}
		fmt.Println(rep.Message)
		return nil
	},
}

func init() {
	addonHardenRoleCmd.Flags().BoolVarP(&hardenRoleYes, "yes", "y", false, "skip the confirmation prompt")
	addonHardenRoleCmd.Flags().BoolVar(&hardenRoleDryRun, "dry-run", false, "only show what the app would lose")
	addonHardenRoleCmd.Flags().BoolVar(&hardenRoleUndo, "undo", false, "make the app's role a superuser again")
	projectAddonCmd.AddCommand(addonHardenRoleCmd)
}

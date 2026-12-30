// Command vcluster-name-audit finds virtual objects that vCluster maps to the
// same host name, and plans new names for the losers only.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

const usage = `usage:
  vcluster-name-audit audit --vcluster NAME FILE...
  vcluster-name-audit plan  --vcluster NAME [--host FILE] [--names FILE [--write]] FILE...

FILE is a manifest or the output of "kubectl get ... -o json|yaml", read inside
the virtual cluster; "-" is standard input.

exit status: 0 no collision, or a plan was made; 1 audit found collisions; 2 error
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "audit" && args[0] != "plan" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, usage) }
	vcluster := flags.String("vcluster", "", "")
	var host, names string
	var write bool
	if args[0] == "plan" {
		flags.StringVar(&host, "host", "", "")
		flags.StringVar(&names, "names", "", "")
		flags.BoolVar(&write, "write", false, "")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}

	collided, err := false, error(nil)
	switch {
	case len(validation.IsDNS1123Label(*vcluster)) > 0:
		err = errors.New("--vcluster must be the name of the vCluster")
	case flags.NArg() == 0:
		err = errors.New("no input files")
	case write && names == "":
		err = errors.New("--write needs --names")
	case args[0] == "audit":
		collided, err = audit(stdout, *vcluster, flags.Args())
	default:
		err = plan(stdout, *vcluster, host, names, write, flags.Args())
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if collided {
		return 1
	}
	return 0
}

func audit(w io.Writer, vcluster string, files []string) (bool, error) {
	inv, err := readInventory(files)
	if err != nil {
		return false, err
	}
	collisions := findCollisions(inv, vcluster)
	fmt.Fprintf(w, "%d objects checked, %d collisions\n", len(inv.Created), len(collisions))
	printSkipped(w, inv)
	for _, c := range collisions {
		fmt.Fprintf(w, "\n%s\n  cause: %s\n", c.HostName, c.cause(vcluster))
		for _, o := range c.Objects {
			fmt.Fprintf(w, "  - %s\n", o)
		}
	}
	return len(collisions) > 0, nil
}

func plan(w io.Writer, vcluster, hostPath, namesPath string, write bool, files []string) error {
	inv, err := readInventory(files)
	if err != nil {
		return err
	}
	var saved, onHost map[Object]string
	if namesPath != "" {
		if saved, err = loadNames(namesPath, vcluster); err != nil {
			return err
		}
	}
	if hostPath != "" {
		if onHost, err = readHostNames(hostPath, vcluster); err != nil {
			return err
		}
	}
	recorded, err := mergeNames(saved, onHost)
	if err != nil {
		return err
	}
	p, err := makePlan(inv, recorded, vcluster)
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "%d objects: %d keep their name, %d get a new one\n",
		len(inv.Created), len(inv.Created)-len(p.Moves), len(p.Moves))
	printSkipped(w, inv)
	for _, m := range p.Moves {
		fmt.Fprintf(w, "\n%s\n  from  %s\n  to    %s\n  kept by %s", m.Object, m.Legacy, m.New, m.Keeper)
		if m.Assumed {
			fmt.Fprint(w, " (ASSUMED from age, then name: pass --host to be sure)")
		}
		fmt.Fprintln(w)
	}
	if write {
		// Compare with the file, not with recorded: names read from the host
		// are new to the file even though the plan did not make them.
		added := len(p.Names) - len(saved)
		if added > 0 {
			if err := saveNames(namesPath, vcluster, p.Names); err != nil {
				return err
			}
		}
		fmt.Fprintf(w, "\n%d names added to the names file\n", added)
	}
	return nil
}

func printSkipped(w io.Writer, inv Inventory) {
	var kinds []string
	for kind, n := range inv.Skipped {
		kinds = append(kinds, fmt.Sprintf("%s (%d)", kind, n))
	}
	if len(kinds) > 0 {
		sort.Strings(kinds)
		fmt.Fprintf(w, "not checked, kind not covered: %s\n", strings.Join(kinds, ", "))
	}
}

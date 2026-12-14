package fleet

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"charm.land/huh/v2"
)

// askRouters asks which routers a menu entry is about.
func askRouters(title string, one bool) ([]string, error) {
	hint := `Numbers separated by spaces, or "all" - for example: 3 5 7`
	if one {
		hint = "Its number - for example: 3"
	}
	var answer string
	err := huh.NewInput().Title(title).Description(hint).Value(&answer).Validate(func(s string) error {
		f := strings.Fields(s)
		if len(f) == 0 || one && len(f) != 1 {
			return errors.New(strings.ToLower(hint[:1]) + hint[1:])
		}
		return nil
	}).Run()
	return strings.Fields(answer), err
}

func confirm(question string) (bool, error) {
	var yes bool
	err := huh.NewConfirm().Title(question).Affirmative("Yes").Negative("No").Value(&yes).Run()
	return yes, err
}

// menu is what a double click gets: the everyday commands to choose from.
// Each one runs as this same program with the matching arguments, so the
// menu and the command line can never do different things.
func menu(siteFlag string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	a, err := newApp(siteFlag)
	if err != nil {
		return err
	}
	title := fmt.Sprintf("fleet %s  -  %s* via %s  -  OpenWrt %s", versionString(), a.cfg.Prefix, a.cfg.Jump.Host, fw.Version)
	choice := "status"
	for {
		err := huh.NewSelect[string]().Title(title).Options(
			huh.NewOption("Status of all routers", "status"),
			huh.NewOption("Check this computer and my access", "doctor"),
			huh.NewOption("Show my SSH key", "key"),
			huh.NewOption("Open a shell on a router", "ssh"),
			huh.NewOption("Package updates: what is waiting", "packages"),
			huh.NewOption("Refresh kit, settings and keys on all routers", "harden"),
			huh.NewOption("Upgrade: rehearse (nothing is flashed)", "check"),
			huh.NewOption("Upgrade: flash routers", "upgrade"),
			huh.NewOption("Set up a new router (cabled to this computer)", "provision"),
			huh.NewOption("Quit", "quit"),
		).Value(&choice).Run()
		if err != nil || choice == "quit" {
			return nil // Ctrl-C and Esc leave the menu as well
		}

		var args []string
		switch choice {
		case "status", "doctor", "key", "packages":
			args = []string{choice}
		case "ssh":
			r, err := askRouters("Shell on which router?", true)
			if err != nil {
				continue
			}
			args = append([]string{"ssh"}, r...)
		case "harden":
			if yes, err := confirm("Install the current kit, settings and keys on all routers that are online?"); err != nil || !yes {
				continue
			}
			args = []string{"harden", "all"}
		case "check":
			r, err := askRouters("Rehearse the upgrade on which routers?", false)
			if err != nil {
				continue
			}
			args = append([]string{"upgrade", "--check"}, r...)
		case "upgrade":
			r, err := askRouters("Flash which routers?", false)
			if err != nil {
				continue
			}
			question := fmt.Sprintf("Flash OpenWrt %s on %s now? Each router is offline for about two minutes.", fw.Version, strings.Join(r, ", "))
			if yes, err := confirm(question); err != nil || !yes {
				continue
			}
			args = append([]string{"upgrade"}, r...)
		case "provision":
			r, err := askRouters("Which number does the new router get?", true)
			if err != nil {
				continue
			}
			args = append([]string{"provision"}, r...)
			yes, err := confirm("If the router does not run the fleet image yet: flash it now? This erases its settings.")
			if err != nil {
				continue
			}
			if yes {
				args = append(args, "--flash")
			}
		}

		fmt.Println()
		cmd := exec.Command(self, append([]string{"--site", a.site}, args...)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Run() // the command has reported its own failure
		fmt.Print("\nPress Enter to return to the menu. ")
		bufio.NewReader(os.Stdin).ReadString('\n')
		fmt.Println()
	}
}

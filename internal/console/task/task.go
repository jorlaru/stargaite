// Package task holds the console's tasks: each one asks through a ui.UI,
// reads and changes the proxy only through a proxy.Proxy and touches the
// machine only through a host.Host, so it runs the same in the plain and in
// the guided front.
package task

import (
	"context"
	"errors"

	"github.com/jorlaru/stargaite/internal/console/host"
	"github.com/jorlaru/stargaite/internal/console/proxy"
	"github.com/jorlaru/stargaite/internal/console/ui"
)

// Func runs a task. A non-empty result is said when it ends.
type Func func(ctx context.Context, u *ui.UI, px *proxy.Proxy, h *host.Host) (string, error)

// ErrEnd is returned by a task, with its result, when nothing is left for
// the session to do (Uninstall): main says the result and exits 0.
var ErrEnd = errors.New("the session ends")

// endWith is err as an error that ends the session (errors.Is ErrEnd) with
// err's text alone: main prints it and exits 1.
func endWith(err error) error { return ended{err} }

type ended struct{ err error }

func (e ended) Error() string        { return e.err.Error() }
func (e ended) Is(target error) bool { return target == ErrEnd }

// Track has every write or paid call through px or h mark u's stage
// changed, which ends going back (phase-8 design section 5.2): the guided
// session's wiring.
func Track(u *ui.UI, px *proxy.Proxy, h *host.Host) {
	px.OnChange(u.Changed)
	h.OnChange(u.Changed)
}

// Entry is a subcommand: its label, its name, the value flags and the
// boolean flags it takes, the answers it gives by question ID (Preset, never
// a flag's), and its step table. A flag's name is the ID of the question it
// answers; Args, when set, is the ID its positional arguments answer,
// joined by commas.
type Entry struct {
	Label, Sub   string
	Flags, Bools []string
	Args         string
	Preset       map[string]string
	Steps        []ui.Step
	Run          Func
}

// Menu returns the subcommands, a new slice on each call.
func Menu() []Entry {
	return []Entry{
		{Label: "First run", Sub: "install",
			Flags: []string{"port", "provider", "base-url", "protocol", "api-key-env", "key-env", "model", "alias", "fallback",
				"max-output-tokens", "effort", "input-price", "output-price", "key-name", "rpm-limit"},
			Bools: []string{"replace", "allow-private-network", "yes", "reverify"},
			Steps: firstSteps(), Run: FirstRun},
		{Label: "Add providers", Sub: "provider",
			Flags: []string{"provider", "base-url", "protocol", "api-key-env", "key-env"},
			Bools: []string{"replace", "allow-private-network", "yes"},
			Steps: addSteps(), Run: AddProviders},
		{Label: "Make an alias", Sub: "alias",
			Flags: []string{"provider", "base-url", "protocol", "api-key-env", "key-env", "model", "alias", "fallback",
				"max-output-tokens", "effort", "input-price", "output-price"},
			Bools: []string{"replace", "allow-private-network", "yes", "reverify"},
			Steps: makeSteps(), Run: MakeAlias},
		{Label: "Give an app or agent its key", Sub: "key",
			Flags: []string{"alias", "key-name", "rpm-limit"}, Bools: []string{"yes"}, Steps: giveSteps(), Run: GiveKey},
		{Label: "Status", Sub: "status", Bools: []string{"check"}, Run: Status},
		{Label: "Set secrets", Sub: "secret", Args: "names", Bools: []string{"unset"}, Steps: secretSteps(), Run: SetSecrets},
		{Label: "Open to the network", Sub: "remote", Flags: []string{"address", "tls", "tls-cert", "tls-key", "tls-name", "tls-ca"},
			Bools: []string{"yes"}, Steps: remoteSteps(), Run: OpenToNetwork},
		{Label: "Upgrade", Sub: "upgrade", Flags: []string{"legacy-backup"}, Bools: []string{"yes", "rebuild"},
			Steps: upgradeSteps(), Run: Upgrade},
		{Label: "See logs", Sub: "logs", Bools: []string{"follow"}, Steps: logSteps(), Run: SeeLogs},
		{Label: "Uninstall", Sub: "uninstall", Bools: []string{"yes"}, Steps: uninstallSteps(), Run: Uninstall},
		{Label: "Back up or restore", Sub: "backup", Preset: map[string]string{"what": "backup"}, Steps: backupSteps(), Run: BackUpOrRestore},
		{Label: "Back up or restore", Sub: "restore", Flags: []string{"from"}, Bools: []string{"yes"},
			Preset: map[string]string{"what": "restore"}, Steps: backupSteps(), Run: BackUpOrRestore},
		{Label: "Stop or start", Sub: "stop", Bools: []string{"yes"}, Preset: map[string]string{"action": "stop"}, Steps: stopSteps(), Run: StopOrStart},
		{Label: "Stop or start", Sub: "start", Preset: map[string]string{"action": "start"}, Steps: stopSteps(), Run: StopOrStart},
		{Label: "Stop or start", Sub: "restart", Bools: []string{"yes"}, Preset: map[string]string{"action": "restart"}, Steps: stopSteps(),
			Run: StopOrStart},
	}
}

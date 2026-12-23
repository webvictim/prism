package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/webvictim/prism/internal/machineid"
	"github.com/webvictim/prism/internal/tbot"
	"github.com/webvictim/prism/internal/tshwrap"
)

// cmdTbotLabel puts tbot.MachineLabel on this machine's bot, for a bot
// made before bootstrap and reset labelled them. Without the label a
// reset on another machine with the same short hostname can't tell the
// bot is in use, and deletes it.
//
// It reads the bot as the cluster has it and writes that back with the
// label added. Re-applying prism's bot.yaml would be shorter, but an
// upsert rebuilds the bot's user from the spec it is given (Teleport's
// UpsertBot keeps only the generation label and the delegation), so
// anything set on the bot by hand would be lost. The join state lives on
// the token and the bot instances, which an upsert doesn't touch, so a
// running tbot carries on.
func cmdTbotLabel(args []string) error {
	fs := flag.NewFlagSet("tbot label", flag.ContinueOnError)
	dir := fs.String("dir", "", "tbot working directory (default ~/.config/prism/tbot, or the configured tbot.dir)")
	proxy := fs.String("proxy", "", "Teleport proxy host:port (default: prism's config, then the tbot directory's saved config, then `tsh status`)")
	dryRun := fs.Bool("dry-run", false, "say what would change and change nothing")
	markDone := fs.Bool("mark-done", false, "record that this machine's bot is labelled already, without asking the cluster (for a bot labelled by hand or by an earlier build); only stops `prism doctor` suggesting this")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	resolvedDir, err := resolveTbotDir(*dir)
	if err != nil {
		return err
	}
	sidecar, err := tbot.LoadSidecar(resolvedDir)
	if err != nil {
		return fmt.Errorf("read %s: %w (set this machine up with `prism tbot bootstrap` or `prism tbot reset`)", tbot.SidecarPath(resolvedDir), err)
	}
	name := sidecar.BotName
	if name == "" {
		// Sidecars from before names were saved used the hostname's.
		name = tbot.LocalNames().Bot
	}

	current, err := machineid.Current()
	if err != nil || current == "" {
		return fmt.Errorf("cannot read this machine's id (%v), so there is nothing to label the bot with", err)
	}
	if sidecar.MachineID != "" && sidecar.MachineID != current {
		return fmt.Errorf("this tbot directory was set up on another machine, so bot/%s is that machine's.\n"+
			"Give this one its own bot with `prism tbot reset`", name)
	}
	mine := tbot.MachineHash(current)

	if *markDone {
		// Nothing in the cluster is read or changed: this is the user's
		// word that the bot is labelled, for doctor.
		if err := recordBotLabel(resolvedDir, sidecar, current, mine, *dryRun); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "prism tbot label: recorded bot/%s as labelled (%s=%s) in %s. The cluster wasn't asked; `prism tbot label` without --mark-done checks it.\n",
			name, tbot.MachineLabel, mine, tbot.SidecarPath(resolvedDir))
		return nil
	}

	resolvedProxy, _, err := resolveProxy(*proxy, sidecar)
	if err != nil {
		return err
	}
	tshwrap.SetProxy(resolvedProxy)
	if problem := labelPreflight(resolvedProxy); problem != "" {
		return errors.New(problem)
	}

	out, err := captureTctl(resolvedProxy, "get", "bot/"+name, "--format=json")
	if err != nil {
		return fmt.Errorf("read bot/%s: %w", name, err)
	}
	bot, err := oneBot(out, name)
	if err != nil {
		return err
	}
	switch owner := botLabel(bot); owner {
	case mine:
		fmt.Fprintf(os.Stderr, "prism tbot label: bot/%s is already labelled as this machine's.\n", name)
		return recordBotLabel(resolvedDir, sidecar, current, mine, *dryRun)
	case "":
	default:
		return fmt.Errorf("bot/%s is labelled as another machine's (%s=%s), so prism won't relabel it.\n"+
			"If this machine really uses it, the other one has the same names: give one of them its own\n"+
			"with `prism tbot reset --bot-name … --role-name … --token-name …`", name, tbot.MachineLabel, owner)
	}

	if *dryRun {
		fmt.Fprintf(os.Stderr, "prism tbot label: would add %s=%s to bot/%s on %s, changing nothing else.\n"+
			"prism tbot label: --dry-run, nothing was changed.\n", tbot.MachineLabel, mine, name, resolvedProxy)
		return nil
	}

	setBotLabel(bot, mine)
	body, err := json.Marshal(bot)
	if err != nil {
		return err
	}
	tmp := filepath.Join(resolvedDir, ".bot-label.json")
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	defer os.Remove(tmp)
	if _, err := runTctl(resolvedProxy, "create", "--force", "-f", tmp); err != nil {
		return fmt.Errorf("update bot/%s: %w", name, err)
	}

	// Read it back: a tctl that took the file but dropped the label would
	// otherwise be recorded as done.
	out, err = captureTctl(resolvedProxy, "get", "bot/"+name, "--format=json")
	if err != nil {
		return fmt.Errorf("read bot/%s back: %w", name, err)
	}
	if bot, err = oneBot(out, name); err != nil {
		return err
	}
	if got := botLabel(bot); got != mine {
		return fmt.Errorf("bot/%s was updated but reads back with %s=%q, not %q", name, tbot.MachineLabel, got, mine)
	}
	fmt.Fprintf(os.Stderr, "prism tbot label: labelled bot/%s as this machine's. Nothing else about it changed, and tbot carries on.\n", name)
	return recordBotLabel(resolvedDir, sidecar, current, mine, false)
}

// labelPreflight is reset's login check, which is all a label needs:
// tctl, and a live login to the cluster.
func labelPreflight(proxy string) string {
	if _, err := tctlBin(); err != nil {
		return "tctl is not on PATH. It ships with Teleport: `brew install teleport`."
	}
	login := "`tsh login --proxy=" + withDefaultPort(proxy) + "`"
	st, err := tshwrap.StatusJSON()
	switch {
	case err != nil:
		return fmt.Sprintf("could not read your Teleport login (%v). Try %s.", err, login)
	case !st.LoggedIn():
		return fmt.Sprintf("you are not logged in to %s. Run %s.", proxy, login)
	case st.IsExpired():
		return fmt.Sprintf("your login to %s expired at %s. Run %s.", st.Cluster, st.ValidUntil.Local().Format(time.RFC3339), login)
	}
	return ""
}

// oneBot picks bot/name out of `tctl get bot/<name> --format=json`, an
// array, keeping every field as tctl printed it.
func oneBot(out []byte, name string) (map[string]any, error) {
	var bots []map[string]any
	if err := json.Unmarshal(out, &bots); err != nil {
		return nil, fmt.Errorf("parse tctl's output for bot/%s: %w", name, err)
	}
	for _, b := range bots {
		if md, _ := b["metadata"].(map[string]any); md != nil && md["name"] == name {
			return b, nil
		}
	}
	return nil, fmt.Errorf("the cluster has no bot/%s; set this machine up with `prism tbot reset`", name)
}

func botLabel(bot map[string]any) string {
	md, _ := bot["metadata"].(map[string]any)
	labels, _ := md["labels"].(map[string]any)
	v, _ := labels[tbot.MachineLabel].(string)
	return v
}

func setBotLabel(bot map[string]any, value string) {
	md, _ := bot["metadata"].(map[string]any)
	if md == nil {
		md = map[string]any{}
		bot["metadata"] = md
	}
	labels, _ := md["labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
		md["labels"] = labels
	}
	labels[tbot.MachineLabel] = value
}

// recordBotLabel notes the label in the sidecar, for doctor, along with
// the machine id when none was recorded yet.
func recordBotLabel(dir string, sidecar *tbot.SidecarConfig, current, label string, dryRun bool) error {
	if dryRun || (sidecar.BotLabel == label && sidecar.MachineID == current) {
		return nil
	}
	sidecar.BotLabel = label
	if sidecar.MachineID == "" {
		sidecar.MachineID = current
	}
	return tbot.SaveSidecar(dir, sidecar)
}

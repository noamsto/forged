package cli

import (
	"flag"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/ghcompat"
)

var skillFence = regexp.MustCompile("(?s)```[a-z]*\n(.*?)```")

func skillCommands(t *testing.T) [][]string {
	t.Helper()
	body, err := os.ReadFile("../../skills/forged/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	var cmds [][]string
	for _, m := range skillFence.FindAllStringSubmatch(string(body), -1) {
		for line := range strings.SplitSeq(m[1], "\n") {
			if f := strings.Fields(line); len(f) > 1 && f[0] == "forged" {
				cmds = append(cmds, f[1:])
			}
		}
	}
	return cmds
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestSkillCommandsMatchCLI(t *testing.T) {
	cmds := skillCommands(t)
	seen := map[string]bool{}
	for _, args := range cmds {
		seen[args[0]] = true
		switch args[0] {
		case "pr":
			if _, fb := ghcompat.Parse(args); fb != nil {
				t.Errorf("forged %s: would fall back to gh: %s", strings.Join(args, " "), fb.Reason)
			}
		case "watch":
			fs, wf := newWatchFlagSet(io.Discard)
			if err := fs.Parse(args[1:]); err != nil {
				t.Errorf("forged %s: %v", strings.Join(args, " "), err)
			}
			if fs.NArg() != 0 || wf.repo == "" {
				t.Errorf("forged %s: needs flags only and -R", strings.Join(args, " "))
			}
			set := map[string]bool{}
			fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
			if btoi(set["pr"])+btoi(set["ref"])+btoi(set["run"]) > 1 {
				t.Errorf("forged %s: at most one of --pr, --ref, --run", strings.Join(args, " "))
			}
			ref := forge.NormalizeRef(wf.ref)
			var types []forge.EventType
			if wf.events != "" {
				for name := range strings.SplitSeq(wf.events, ",") {
					et := forge.EventType(name)
					if !slices.Contains(eventTypes, et) {
						t.Errorf("forged %s: unknown event %q", strings.Join(args, " "), name)
					} else if !appliesTo(et, ref, wf.run) {
						t.Errorf("forged %s: event %q does not apply to %s", strings.Join(args, " "), name, targetName(ref, wf.run))
					}
					types = append(types, et)
				}
			}
			if ref != "" && !forge.IsBranchName(ref) && len(types) > 0 && !slices.ContainsFunc(types, func(et forge.EventType) bool { return !isRunEvent(et) }) {
				t.Errorf("forged %s: run events need a branch --ref", strings.Join(args, " "))
			}
		case "invalidate":
			if len(args) != 2 {
				t.Errorf("forged %s: want exactly one key", strings.Join(args, " "))
			} else if _, err := parseKeys(args[1]); err != nil {
				t.Errorf("forged %s: %v", strings.Join(args, " "), err)
			}
		case "hooks":
			fs, _ := newHooksFlagSet(io.Discard)
			if err := fs.Parse(args[1:]); err != nil {
				t.Errorf("forged %s: %v", strings.Join(args, " "), err)
			}
			if fs.NArg() != 0 {
				t.Errorf("forged %s: needs flags only", strings.Join(args, " "))
			}
		case "run":
			if _, fb := ghcompat.ParseRun(args); fb != nil {
				t.Errorf("forged %s: would fall back to gh: %s", strings.Join(args, " "), fb.Reason)
			}
		case "job":
			if _, err := ghcompat.ParseJob(args); err != nil {
				t.Errorf("forged %s: %v", strings.Join(args, " "), err)
			}
		case "checks":
			if _, err := ghcompat.ParseChecks(args); err != nil {
				t.Errorf("forged %s: %v", strings.Join(args, " "), err)
			}
		default:
			t.Errorf("forged %s: command not covered by the skill test", strings.Join(args, " "))
		}
	}
	for _, c := range []string{"pr", "run", "job", "checks", "watch", "invalidate", "hooks"} {
		if !seen[c] {
			t.Errorf("SKILL.md has no %s example", c)
		}
	}
}

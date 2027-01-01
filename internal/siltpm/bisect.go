package siltpm

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
)

type bisectState struct {
	OrigLane   string   `json:"orig_lane"`
	OrigTip    string   `json:"orig_tip"`
	Good       string   `json:"good"`
	Bad        string   `json:"bad"`
	Candidates []string `json:"candidates"` // newest (bad) to oldest (after good)
	Current    string   `json:"current"`
}

func bisectPath(root string) string {
	return filepath.Join(vcsDir(root), "bisect.json")
}

func loadBisect(root string) (bisectState, error) {
	var st bisectState
	data, err := os.ReadFile(bisectPath(root))
	if os.IsNotExist(err) {
		return st, fail(3, "no active bisect session (start with: siltpm snap bisect start GOOD BAD)")
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, fail(7, "corrupt bisect state: %v", err)
	}
	return st, nil
}

func saveBisect(root string, st bisectState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return vcsWriteAtomic(bisectPath(root), data, 0600)
}

func applyBisectSnapshot(root, snapID string) error {
	s, err := vcsLoadSnapshot(root, snapID)
	if err != nil {
		return err
	}
	return vcsApplyTreeWithModes(root, vcsFilterTreeSparse(s.Tree, vcsLoadSparse(root)), s.Modes)
}

func (a *App) registerBisectCommand(g *cobra.Command) {
	bisectCmd := a.projectCommand(g, "bisect [GOOD BAD]", "Find the first bad snapshot (stateless GOOD BAD, or start/good/bad/status/reset/run)", cobra.ArbitraryArgs, func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a folder first")
		}
		if len(args) != 2 {
			return fail(2, "use: bisect GOOD BAD, or bisect start|good|bad|status|reset|run")
		}
		good, e := vcsLoadSnapshot(p.Root, args[0])
		if e != nil {
			return e
		}
		bad, e := vcsLoadSnapshot(p.Root, args[1])
		if e != nil {
			return e
		}
		series, e := firstParentRange(p.Root, bad.ID, good.ID)
		if e != nil {
			return e
		}
		if len(series) == 0 {
			return fail(4, "choose different endpoints")
		}
		mid := series[len(series)/2]
		return a.out(map[string]any{"snapshot": mid.ID, "remaining": len(series), "first_bad": len(series) == 1}, "%s · %d candidate(s)", mid.ID, len(series))
	})

	a.projectCommand(bisectCmd, "start GOOD BAD", "Start a stateful bisect session and check out the midpoint", cobra.ExactArgs(2), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a folder first")
		}
		var out map[string]any
		err := vcsWithLock(p.Root, func() error {
			if err := noPendingMerge(p.Root); err != nil {
				return err
			}
			lane, tip, err := cleanTip(p.Root)
			if err != nil {
				return err
			}
			good, err := vcsLoadSnapshot(p.Root, args[0])
			if err != nil {
				return err
			}
			bad, err := vcsLoadSnapshot(p.Root, args[1])
			if err != nil {
				return err
			}
			series, err := firstParentRange(p.Root, bad.ID, good.ID)
			if err != nil {
				return err
			}
			if len(series) == 0 {
				return fail(4, "choose different endpoints")
			}
			cands := make([]string, len(series))
			for i, s := range series {
				cands[i] = s.ID
			}
			mid := cands[len(cands)/2]
			st := bisectState{OrigLane: lane, OrigTip: tip.ID, Good: good.ID, Bad: bad.ID, Candidates: cands, Current: mid}
			if err := applyBisectSnapshot(p.Root, mid); err != nil {
				return err
			}
			if err := saveBisect(p.Root, st); err != nil {
				return err
			}
			out = map[string]any{"current": mid, "remaining": len(cands), "first_bad": len(cands) == 1}
			return nil
		})
		if err != nil {
			return err
		}
		return a.out(out, "Bisecting at %s (%d candidate(s))", out["current"], out["remaining"])
	})

	mark := func(isGood bool) func(*Project, *cobra.Command, []string) error {
		return func(p *Project, c *cobra.Command, _ []string) error {
			if p.Root == "" {
				return fail(3, "link a folder first")
			}
			var out map[string]any
			err := vcsWithLock(p.Root, func() error {
				st, err := loadBisect(p.Root)
				if err != nil {
					return err
				}
				if isGood {
					st.Good = st.Current
				} else {
					st.Bad = st.Current
				}
				series, err := firstParentRange(p.Root, st.Bad, st.Good)
				if err != nil {
					return err
				}
				cands := make([]string, len(series))
				for i, s := range series {
					cands[i] = s.ID
				}
				if len(cands) <= 1 {
					firstBad := st.Bad
					if len(cands) == 1 {
						firstBad = cands[0]
					}
					st.Candidates = cands
					st.Current = firstBad
					if err := saveBisect(p.Root, st); err != nil {
						return err
					}
					out = map[string]any{"first_bad": firstBad, "done": true, "remaining": len(cands)}
					return nil
				}
				mid := cands[len(cands)/2]
				st.Candidates = cands
				st.Current = mid
				if err := applyBisectSnapshot(p.Root, mid); err != nil {
					return err
				}
				if err := saveBisect(p.Root, st); err != nil {
					return err
				}
				out = map[string]any{"current": mid, "done": false, "remaining": len(cands)}
				return nil
			})
			if err != nil {
				return err
			}
			if done, _ := out["done"].(bool); done {
				return a.out(out, "First bad snapshot: %s", out["first_bad"])
			}
			return a.out(out, "Bisecting at %s (%d candidate(s))", out["current"], out["remaining"])
		}
	}
	a.projectCommand(bisectCmd, "good", "Mark current bisect snapshot good and advance", cobra.NoArgs, mark(true))
	a.projectCommand(bisectCmd, "bad", "Mark current bisect snapshot bad and advance", cobra.NoArgs, mark(false))

	a.projectCommand(bisectCmd, "status", "Inspect active bisect state", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a folder first")
		}
		st, err := loadBisect(p.Root)
		if err != nil {
			return err
		}
		return a.out(st, "Bisect at %s · good=%s bad=%s · %d remaining", st.Current, st.Good, st.Bad, len(st.Candidates))
	})

	a.projectCommand(bisectCmd, "reset", "End bisect session and restore original working tree", cobra.NoArgs, func(p *Project, c *cobra.Command, _ []string) error {
		if p.Root == "" {
			return fail(3, "link a folder first")
		}
		var origTip string
		err := vcsWithLock(p.Root, func() error {
			st, err := loadBisect(p.Root)
			if err != nil {
				return err
			}
			origTip = st.OrigTip
			if err := applyBisectSnapshot(p.Root, st.OrigTip); err != nil {
				return err
			}
			return os.Remove(bisectPath(p.Root))
		})
		if err != nil {
			return err
		}
		return a.out(map[string]any{"restored": origTip}, "Bisect reset; restored %s", origTip)
	})

	runCmd := a.projectCommand(bisectCmd, "run -- CMD [ARGS...]", "Automatically bisect using a test command (0=good, non-zero=bad) and reset cleanly", cobra.MinimumNArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a folder first")
		}
		goodRef, _ := c.Flags().GetString("good")
		badRef, _ := c.Flags().GetString("bad")
		if goodRef == "" || badRef == "" {
			return fail(2, "supply --good GOOD and --bad BAD")
		}
		timeout, _ := c.Flags().GetDuration("timeout")
		if timeout <= 0 || timeout > 10*time.Minute {
			return fail(2, "timeout must be between 1s and 10m")
		}
		var origTip, firstBad string
		var steps int
		err := vcsWithLock(p.Root, func() error {
			if err := noPendingMerge(p.Root); err != nil {
				return err
			}
			_, tip, err := cleanTip(p.Root)
			if err != nil {
				return err
			}
			origTip = tip.ID
			defer func() {
				_ = applyBisectSnapshot(p.Root, origTip)
				_ = os.Remove(bisectPath(p.Root))
			}()
			good, err := vcsLoadSnapshot(p.Root, goodRef)
			if err != nil {
				return err
			}
			bad, err := vcsLoadSnapshot(p.Root, badRef)
			if err != nil {
				return err
			}
			curGood, curBad := good.ID, bad.ID
			for {
				series, err := firstParentRange(p.Root, curBad, curGood)
				if err != nil {
					return err
				}
				if len(series) <= 1 {
					firstBad = curBad
					if len(series) == 1 {
						firstBad = series[0].ID
					}
					return nil
				}
				mid := series[len(series)/2].ID
				if err := applyBisectSnapshot(p.Root, mid); err != nil {
					return err
				}
				ctx, cancel := context.WithTimeout(c.Context(), timeout)
				cmd := exec.CommandContext(ctx, args[0], args[1:]...)
				cmd.Dir = p.Root
				runErr := cmd.Run()
				cancel()
				steps++
				if runErr == nil {
					curGood = mid
				} else {
					curBad = mid
				}
			}
		})
		if err != nil {
			return err
		}
		res := map[string]any{"first_bad": firstBad, "steps": steps, "restored": origTip}
		return a.out(res, "First bad snapshot: %s (%d step(s); restored %s)", firstBad, steps, origTip)
	})
	runCmd.Flags().String("good", "", "Known good snapshot/tag")
	runCmd.Flags().String("bad", "", "Known bad snapshot/tag")
	runCmd.Flags().Duration("timeout", 2*time.Minute, "Per-step command timeout")
}

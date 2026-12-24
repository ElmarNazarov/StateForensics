package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/service"
)

// §9 surface commands: entity views, reconciliation resume/review, rule components and plan
// cancel (same permissions as the API: the server decides).

func cmdEntity(a *app) *cobra.Command {
	var rec string
	c := &cobra.Command{Use: "entity", Short: "Inspect one logical entity across sources"}
	views := &cobra.Command{Use: "views LOGICAL_ID", Args: cobra.ExactArgs(1), Short: "State of an entity (<entityType>:<key>) in every source of a completed reconciliation, with evidence references", RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		v, err := cl.EntityViews(cmd.Context(), p, args[0], rec)
		if err != nil {
			return err
		}
		a.print(v, func(w io.Writer) {
			fmt.Fprintf(w, "entity\t%v (%v)\nidentity\t%v\nreconciliation\t%v\ncutoff\t%v\nrule_hash\t%v\nevents_digest\t%v\n", v["logical_id"], v["entity_type"], v["identity"], v["reconciliation_id"], v["cutoff"], v["rule_hash"], v["events_digest"])
			views, _ := v["views"].([]any)
			for _, x := range views {
				sv, _ := x.(map[string]any)
				fields, _ := json.Marshal(sv["fields"])
				ev, _ := sv["evidence"].([]any)
				fmt.Fprintf(w, "  %v\tpresent=%v\tfields=%s\tevidence=%d\tlast_change=%v\n", sv["source"], sv["present"], fields, len(ev), orDash(sv["last_change"]))
			}
		})
		return nil
	}}
	views.Flags().StringVar(&rec, "reconciliation", "", "reconciliation id (default: the latest completed run declaring the entity type)")
	c.AddCommand(views)
	return c
}

func orDash(v any) any {
	if v == nil || v == "" {
		return "-"
	}
	return v
}

func cmdReconcileResume(a *app) *cobra.Command {
	var key string
	var noWait bool
	c := &cobra.Command{Use: "resume RECONCILIATION_ID", Args: cobra.ExactArgs(1), Short: "Resume a FAILED or CANCELLED reconciliation (same rule set, cutoff and knowledge time, new job)", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		job, err := cl.ResumeReconciliation(ctx, p, args[0], key)
		if err != nil {
			return err
		}
		if !noWait {
			if job, err = cl.Wait(ctx, job.ID); err != nil {
				return err
			}
			if job.State != "SUCCEEDED" {
				return &service.Error{Code: orDefault(job.ErrorCode, service.CodeInternal), Status: 500, Message: job.Error}
			}
		}
		a.print(job, func(w io.Writer) {
			fmt.Fprintf(w, "job\t%s\nstate\t%s\nresumed\t%s\n", job.ID, job.State, args[0])
			var res struct {
				ID string `json:"reconciliation_id"`
			}
			if json.Unmarshal(job.Result, &res) == nil && res.ID != "" {
				fmt.Fprintf(w, "reconciliation\t%s\n", res.ID)
			}
		})
		return nil
	}}
	c.Flags().StringVar(&key, "idempotency-key", "", "idempotency key")
	c.Flags().BoolVar(&noWait, "no-wait", false, "print the submitted job and return without waiting")
	return c
}

func cmdReconcileReview(a *app) *cobra.Command {
	var comment string
	c := &cobra.Command{Use: "review RECONCILIATION_ID accept|reject", Args: cobra.ExactArgs(2), Short: "Reviewer sign-off of a completed reconciliation (not by whoever ran it)", RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		out, err := cl.ReviewReconciliation(cmd.Context(), p, args[0], args[1], comment)
		if err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			fmt.Fprintf(w, "reconciliation\t%v\nreview\t%v by %v\n", out["id"], out["review"], out["reviewed_by"])
		})
		return nil
	}}
	c.Flags().StringVar(&comment, "comment", "", "review comment")
	return c
}

// cmdRuleComponents are "rules mappings|authorities|invariants list|show|propose|approve".
func cmdRuleComponents(a *app) []*cobra.Command {
	var out []*cobra.Command
	for _, comp := range []string{"mappings", "authorities", "invariants"} {
		var ruleset, spec string
		var base int
		var pg paging
		c := &cobra.Command{Use: comp, Short: "Versioned " + comp + " (each change is a new rule-set version that a different reviewer approves)"}
		list := pg.bind(&cobra.Command{Use: "list", RunE: func(cmd *cobra.Command, _ []string) error {
			cl, err := a.conn(cmd.Context())
			if err != nil {
				return err
			}
			p, err := a.proj()
			if err != nil {
				return err
			}
			page, err := pg.read(cmd.Context(), cl, client.RuleComponentPath(p, comp, ruleset))
			if err != nil {
				return err
			}
			a.print(page, func(w io.Writer) {
				for _, it := range page.Items {
					fmt.Fprintf(w, "%v\t%v v%v\t%v\t%v\n", it["id"], it["ruleset"], it["version"], it["status"], it["hash"])
				}
				printNext(w, page.Next)
			})
			return nil
		}})
		list.Flags().StringVar(&ruleset, "ruleset", "", "rule set name")
		show := &cobra.Command{Use: "show RULESET_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			cl, err := a.conn(cmd.Context())
			if err != nil {
				return err
			}
			p, err := a.proj()
			if err != nil {
				return err
			}
			v, err := cl.GetRuleComponent(cmd.Context(), p, comp, args[0])
			if err != nil {
				return err
			}
			a.print(v, func(w io.Writer) {
				b, _ := json.MarshalIndent(v["spec"], "", "  ")
				fmt.Fprintf(w, "%v v%v\t%v\t%v\n%s\n", v["ruleset"], v["version"], v["status"], v["hash"], b)
			})
			return nil
		}}
		propose := &cobra.Command{Use: "propose", Short: "Propose new " + comp + " for a rule set (a new draft version)", RunE: func(cmd *cobra.Command, _ []string) error {
			cl, err := a.conn(cmd.Context())
			if err != nil {
				return err
			}
			p, err := a.proj()
			if err != nil {
				return err
			}
			var body any
			if err := readSpec(spec, &body); err != nil {
				return err
			}
			raw, _ := json.Marshal(body)
			v, err := cl.ProposeRuleComponent(cmd.Context(), p, comp, ruleset, raw, base)
			if err != nil {
				return err
			}
			a.print(v, func(w io.Writer) {
				fmt.Fprintf(w, "ruleset\t%v v%v\nid\t%v\nstatus\t%v\nhash\t%v\n", v["ruleset"], v["version"], v["id"], v["status"], v["hash"])
			})
			return nil
		}}
		propose.Flags().StringVar(&ruleset, "ruleset", "", "rule set name (required)")
		propose.Flags().StringVar(&spec, "spec", "", "YAML or JSON file with the "+comp)
		propose.Flags().IntVar(&base, "base-version", 0, "expected latest version (optimistic concurrency)")
		_ = propose.MarkFlagRequired("ruleset")
		_ = propose.MarkFlagRequired("spec")
		approve := &cobra.Command{Use: "approve RULESET_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			cl, err := a.conn(cmd.Context())
			if err != nil {
				return err
			}
			p, err := a.proj()
			if err != nil {
				return err
			}
			v, err := cl.ApproveRuleComponent(cmd.Context(), p, comp, args[0])
			if err != nil {
				return err
			}
			a.print(v, func(w io.Writer) {
				fmt.Fprintf(w, "approved\t%v v%v by %v\n", v["ruleset"], v["version"], v["approved_by"])
			})
			return nil
		}}
		c.AddCommand(list, show, propose, approve)
		out = append(out, c)
	}
	return out
}

func cmdCancelPlan(a *app) *cobra.Command {
	var reason string
	c := &cobra.Command{Use: "cancel-plan PLAN_ID", Args: cobra.ExactArgs(1), Short: "Withdraw a recovery plan: no further approval or rehearsal; queued rehearsals are cancelled", RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		v, err := cl.CancelPlan(cmd.Context(), p, args[0], reason)
		if err != nil {
			return err
		}
		a.print(v, func(w io.Writer) {
			fmt.Fprintf(w, "plan\t%v\nstate\t%v\ncancelled_by\t%v\n", v["id"], v["state"], v["cancelled_by"])
		})
		return nil
	}}
	c.Flags().StringVar(&reason, "reason", "", "why the plan is withdrawn (recorded in the audit trail)")
	return c
}

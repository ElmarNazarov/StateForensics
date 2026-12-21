package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/service"
)

func orEmpty(v any) any {
	if v == nil {
		return ""
	}
	return v
}

// cmdExperiment runs, approves and lists controlled cause-injection lab experiments.
func cmdExperiment(a *app) *cobra.Command {
	c := &cobra.Command{Use: "experiment", Short: "Controlled cause-injection lab experiments for a finding's hypotheses (lab only; never a historical claim)"}
	var hyp, fault, profile, comment string
	var reject bool
	flags := func(cc *cobra.Command) {
		cc.Flags().StringVar(&hyp, "hypothesis", "", "hypothesis kind (e.g. downstream_processing_failure)")
		cc.Flags().StringVar(&fault, "fault", "", "typed lab fault (default: the profile's first fault that tests the hypothesis)")
		cc.Flags().StringVar(&profile, "profile", "", "lab profile (default compose-demo@1)")
		_ = cc.MarkFlagRequired("hypothesis")
	}
	approve := &cobra.Command{Use: "approve FINDING_ID", Args: cobra.ExactArgs(1), Short: "Record a reviewer decision for one experiment", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		d := "approve"
		if reject {
			d = "reject"
		}
		var out map[string]any
		if err := cl.Post(ctx, client.P(p, "findings", args[0], "experiments", "approvals"), map[string]any{"hypothesis_kind": hyp, "fault": fault, "profile": profile, "decision": d, "comment": comment}, &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			fmt.Fprintf(w, "approval\t%s\ndecision\t%s\nscope\t%s\nexpires\t%v\n", out["id"], out["decision"], out["scope"], out["expires_at"])
		})
		return nil
	}}
	flags(approve)
	approve.Flags().BoolVar(&reject, "reject", false, "reject instead of approve")
	approve.Flags().StringVar(&comment, "comment", "", "review comment")

	run := &cobra.Command{Use: "run FINDING_ID", Args: cobra.ExactArgs(1), Short: "Run an approved experiment: inject the fault, compare with a control run", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var job client.Job
		if err := cl.PostIdem(ctx, client.P(p, "findings", args[0], "experiments"), map[string]any{"hypothesis_kind": hyp, "fault": fault, "profile": profile}, &job, ""); err != nil {
			return err
		}
		if job, err = cl.Wait(ctx, job.ID); err != nil {
			return err
		}
		if job.State != "SUCCEEDED" {
			return &service.Error{Code: orDefault(job.ErrorCode, service.CodeInternal), Status: 500, Message: job.Error}
		}
		var res struct {
			ExperimentID string `json:"experiment_id"`
			Reproduced   bool   `json:"reproduced"`
		}
		_ = json.Unmarshal(job.Result, &res)
		var list struct {
			Items []map[string]any `json:"items"`
		}
		if err := cl.Get(ctx, client.P(p, "findings", args[0], "experiments"), &list); err != nil {
			return err
		}
		var exp map[string]any
		for _, e := range list.Items {
			if e["id"] == res.ExperimentID {
				exp = e
			}
		}
		a.print(exp, func(w io.Writer) {
			fmt.Fprintf(w, "experiment\t%s\nprofile\t%v (%v)\nfault\t%v\nreproduced\t%v\nnote\t%v\n", res.ExperimentID, exp["profile"], exp["fixture_version"], exp["fault"], res.Reproduced, exp["note"])
			var checks []struct {
				Name   string `json:"name"`
				Passed bool   `json:"passed"`
				Detail string `json:"detail"`
			}
			b, _ := json.Marshal(exp["checks"])
			_ = json.Unmarshal(b, &checks)
			for _, c := range checks {
				fmt.Fprintf(w, "  %s\t%s\t%s\n", map[bool]string{true: "pass", false: "FAIL"}[c.Passed], c.Name, c.Detail)
			}
		})
		return nil
	}}
	flags(run)

	list := &cobra.Command{Use: "list FINDING_ID", Args: cobra.ExactArgs(1), Short: "List a finding's experiments", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var out struct {
			Items []map[string]any `json:"items"`
		}
		if err := cl.Get(ctx, client.P(p, "findings", args[0], "experiments"), &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			for _, e := range out.Items {
				fmt.Fprintf(w, "%v\t%v\t%v\t%v\treproduced=%v\n", e["id"], e["hypothesis_kind"], e["fault"], e["profile"], e["reproduced"])
			}
		})
		return nil
	}}
	c.AddCommand(approve, run, list)
	return c
}

// cmdManifest prints a plan's ValidatedPlan manifest.
func cmdManifest(a *app) *cobra.Command {
	return &cobra.Command{Use: "manifest PLAN_ID", Args: cobra.ExactArgs(1), Short: "ValidatedPlan manifest of a recovery plan (versions, alternatives, effect diff, lab evidence, validation recipe)", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var out map[string]any
		if err := cl.Get(ctx, client.P(p, "recovery-plans", args[0], "manifest"), &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			fmt.Fprintf(w, "plan\t%v\nverdict\t%v\nselected\t%v\n", out["plan_id"], out["verdict"], out["selected"])
			if t, ok := out["trial"].(map[string]any); ok {
				fmt.Fprintf(w, "trial\t%v (%v)\n", t["id"], t["verdict"])
			}
			if r, ok := out["risks"].([]any); ok {
				for _, x := range r {
					fmt.Fprintf(w, "risk\t%v\n", x)
				}
			}
			if v, ok := out["validation_recipe"].(map[string]any); ok {
				fmt.Fprintf(w, "validate\t%v\n", v["command"])
			}
		})
		return nil
	}}
}

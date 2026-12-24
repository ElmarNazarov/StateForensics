package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/engine"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
	"github.com/stateforensics/stateforensics/internal/service"
)

type app struct {
	server, token, project, dataDir, output, importRoot string

	rt *sfrt.Runtime
	c  *client.Client
}

func (a *app) local() bool { return a.server == "" }

func (a *app) cfgPath() string { return filepath.Join(a.dataDir, "cli.json") }

type cliCfg struct {
	Project string `json:"project"`
	Token   string `json:"local_token,omitempty"`
}

func (a *app) loadCfg() cliCfg {
	var c cliCfg
	if b, err := os.ReadFile(a.cfgPath()); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	return c
}

func (a *app) saveCfg(c cliCfg) error {
	if err := os.MkdirAll(a.dataDir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(a.cfgPath(), b, 0o600)
}

func localSubject() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		n := u.Username
		if i := strings.LastIndexAny(n, `\/`); i >= 0 {
			n = n[i+1:]
		}
		return "local:" + strings.ToLower(n)
	}
	return "local:user"
}

// conn returns an API client: remote over HTTP, or the same API served in-process over the
// local data directory (personal mode, loopback-free, self-approval audited).
func (a *app) conn(ctx context.Context) (*client.Client, error) {
	if a.c != nil {
		return a.c, nil
	}
	if !a.local() {
		if a.token == "" {
			return nil, &service.Error{Code: service.CodeUnauthenticated, Status: 401, Message: "--token or SF_TOKEN is required with --server"}
		}
		a.c = client.New(a.server, a.token)
		return a.c, nil
	}
	rt, err := sfrt.Open(ctx, sfrt.Options{DataDir: a.dataDir, ImportRoot: a.importRoot, Local: true, InlineJobs: true})
	if err != nil {
		return nil, err
	}
	a.rt = rt
	cfg := a.loadCfg()
	tok := cfg.Token
	if tok == "" {
		if _, err := auth.Authenticate(ctx, rt.Svc.Store, tok); err != nil {
			tok = ""
		}
	}
	if tok != "" {
		if _, err := auth.Authenticate(ctx, rt.Svc.Store, tok); err != nil {
			tok = ""
		}
	}
	if tok == "" {
		// Short-lived and re-issued automatically: the in-process token never leaves this
		// machine, and a copied cli.json stops working within a day.
		t, _, err := auth.IssueToken(ctx, rt.Svc.Store, localSubject(), []string{"admin"}, nil, 24*time.Hour)
		if err != nil {
			return nil, err
		}
		tok = t
		cfg.Token = tok
		if err := a.saveCfg(cfg); err != nil {
			return nil, err
		}
	}
	a.c = client.InProcess(api.New(rt.Svc).Handler(), tok)
	return a.c, nil
}

func (a *app) close() {
	if a.rt != nil {
		a.rt.Close()
	}
}

func (a *app) proj() (string, error) {
	if a.project != "" {
		return a.project, nil
	}
	if p := a.loadCfg().Project; p != "" {
		return p, nil
	}
	return "", service.Invalid("no project selected: use --project, SF_PROJECT or `stateforensics init`")
}

func (a *app) print(v any, text func(w io.Writer)) {
	if a.output == "id" {
		// Scripting mode: the object's id, or one id per line for a page of items.
		b, _ := json.Marshal(v)
		var one struct {
			ID    string `json:"id"`
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		_ = json.Unmarshal(b, &one)
		if one.ID != "" {
			fmt.Println(one.ID)
		}
		for _, it := range one.Items {
			fmt.Println(it.ID)
		}
		return
	}
	if a.output == "json" || text == nil {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	text(tw)
	tw.Flush()
}

func readSpec(path string, out any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return service.Invalid("read %s: %v", path, err)
	}
	j, err := yaml.YAMLToJSON(b)
	if err != nil {
		return service.Invalid("parse %s: %v", path, err)
	}
	dec := json.NewDecoder(strings.NewReader(string(j)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return service.Invalid("%s: %v", path, err)
	}
	return nil
}

func newRoot() *cobra.Command {
	a := &app{}
	root := &cobra.Command{Use: "stateforensics", Short: "Read-only cross-system state forensics: reconcile, explain, rehearse recovery in a lab", SilenceUsage: true, SilenceErrors: true,
		PersistentPostRun: func(*cobra.Command, []string) { a.close() }}
	pf := root.PersistentFlags()
	pf.StringVar(&a.server, "server", os.Getenv("SF_SERVER"), "API base URL (empty = local in-process backend)")
	pf.StringVar(&a.token, "token", os.Getenv("SF_TOKEN"), "API token for --server")
	pf.StringVarP(&a.project, "project", "p", os.Getenv("SF_PROJECT"), "project id")
	pf.StringVar(&a.dataDir, "data-dir", sfrt.DefaultDataDir(), "local data directory")
	pf.StringVar(&a.importRoot, "import-root", envOr("SF_IMPORT_ROOT", "."), "root directory for file imports (local backend)")
	pf.StringVarP(&a.output, "output", "o", "text", "output format: text|json|id")
	root.Version = service.Version
	root.PersistentPreRun = func(*cobra.Command, []string) {
		// HTTP access logs are for servers; the CLI stays quiet unless SF_LOG=debug.
		if os.Getenv("SF_LOG") != "debug" {
			slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
		}
	}
	root.AddCommand(cmdInit(a), cmdDoctor(a), cmdProject(a), cmdToken(a), cmdSource(a), cmdSnapshot(a), cmdRules(a), cmdReconcile(a), cmdStatus(a), cmdFindings(a), cmdFinding(a), cmdCancel(a),
		cmdExplain(a), cmdPlan(a), cmdApprove(a), cmdRehearse(a), cmdVerify(a), cmdManifest(a), cmdExperiment(a), cmdExport(a), cmdReplay(a), cmdDetokenize(a), cmdSchedule(a), cmdCrosswalk(a), cmdBackup(a), cmdRestore(a), cmdAudit(a), cmdKeygen(a),
		cmdEntity(a), cmdCancelPlan(a))
	return root
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// ---------------------------------------------------------------- init / doctor / project

func cmdInit(a *app) *cobra.Command {
	var name string
	c := &cobra.Command{Use: "init", Short: "Create the local data directory, a local token and a project", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		var p map[string]any
		if err := cl.Post(cmd.Context(), "/v1/projects", map[string]any{"name": name}, &p); err != nil {
			return err
		}
		cfg := a.loadCfg()
		cfg.Project = p["id"].(string)
		if err := a.saveCfg(cfg); err != nil {
			return err
		}
		a.print(p, func(w io.Writer) {
			fmt.Fprintf(w, "project\t%s\nname\t%s\ndata dir\t%s\nmode\t%s\n", p["id"], p["name"], a.dataDir, map[bool]string{true: "local (personal; self-approval audited)", false: a.server}[a.local()])
		})
		return nil
	}}
	c.Flags().StringVar(&name, "name", "default", "project name")
	return c
}

func cmdDoctor(a *app) *cobra.Command {
	return &cobra.Command{Use: "doctor", Short: "Check versions, runtime, memory/disk, store, CAS, lab, capabilities and permissions", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			fmt.Fprintln(os.Stderr, "engine binary:", sfrt.EngineBin())
			return err
		}
		var checks []service.DoctorCheck
		if err := cl.Get(cmd.Context(), "/v1/ops/doctor", &checks); err != nil {
			return err
		}
		a.print(checks, func(w io.Writer) {
			for _, c := range checks {
				fmt.Fprintf(w, "%s\t%s\t%s\n", doctorLevel(c), c.Name, c.Detail)
			}
		})
		// Warnings (for example no lab configured) keep exit 0; any failed check is an
		// infrastructure error (exit 5).
		if !doctorHealthy(checks) {
			return &exitError{code: 5}
		}
		return nil
	}}
}

func cmdProject(a *app) *cobra.Command {
	var projPaging paging
	c := &cobra.Command{Use: "project", Short: "Manage projects and members"}
	c.AddCommand(&cobra.Command{Use: "create NAME", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		var p map[string]any
		if err := cl.Post(cmd.Context(), "/v1/projects", map[string]any{"name": args[0]}, &p); err != nil {
			return err
		}
		a.print(p, func(w io.Writer) { fmt.Fprintf(w, "%s\t%s\n", p["id"], p["name"]) })
		return nil
	}}, projPaging.bind(&cobra.Command{Use: "list", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		pg, err := projPaging.read(cmd.Context(), cl, "/v1/projects")
		if err != nil {
			return err
		}
		cur := a.loadCfg().Project
		a.print(pg, func(w io.Writer) {
			for _, p := range pg.Items {
				mark := " "
				if p["id"] == cur {
					mark = "*"
				}
				fmt.Fprintf(w, "%s %s\t%s\n", mark, p["id"], p["name"])
			}
			printNext(w, pg.Next)
		})
		return nil
	}}), &cobra.Command{Use: "use PROJECT_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cfg := a.loadCfg()
		cfg.Project = args[0]
		return a.saveCfg(cfg)
	}}, &cobra.Command{Use: "add-member SUBJECT ROLE", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		return cl.Post(cmd.Context(), client.P(p, "members"), map[string]any{"subject": args[0], "role": args[1]}, nil)
	}}, &cobra.Command{Use: "ai on|off [PROVIDER]", Args: cobra.RangeArgs(1, 2), Short: "Enable/disable AI assistance (off by default)", RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		prov := "off"
		if args[0] == "on" {
			prov = "local"
			if len(args) > 1 {
				prov = args[1]
			}
		}
		req, _ := json.Marshal(map[string]any{"enabled": args[0] == "on", "provider": prov})
		var out map[string]any
		err = cl.Do(cmd.Context(), "PUT", client.P(p, "ai"), json.RawMessage(req), &out, nil)
		if err == nil {
			a.print(out, nil)
		}
		return err
	}}, &cobra.Command{Use: "policy", Short: "Show the project policy in force (version, hash, self-approval, export, role overrides)", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var out map[string]any
		if err := cl.Get(cmd.Context(), client.P(p, "policy"), &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			fmt.Fprintf(w, "version\t%v\nhash\t%v\nallow_self_approval\t%v (effective: %v)\nexport_allowed\t%v\nrole_overrides\t%v\n", out["version"], out["hash"], out["allow_self_approval"],
				out["effective_self_approval"], out["export_allowed"], out["role_overrides"])
		})
		return nil
	}}, cmdBreakGlass(a))
	return c
}

// cmdBreakGlass gives a global administrator an explicit, expiring and audited membership of
// a project (administrators have no implicit project access).
func cmdBreakGlass(a *app) *cobra.Command {
	var role, reason string
	var ttl int
	c := &cobra.Command{Use: "break-glass", Short: "Global admins: take an expiring, audited auditor/owner membership of the project (needs --reason)", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var out map[string]any
		if err := cl.Post(cmd.Context(), client.P(p, "break-glass"), map[string]any{"role": role, "reason": reason, "ttl_hours": ttl}, &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			fmt.Fprintf(w, "role\t%v\nexpires\t%v\n(recorded in the project's audit trail as member.add.breakglass)\n", out["role"], out["expires_at"])
		})
		return nil
	}}
	c.Flags().StringVar(&role, "role", "auditor", "auditor (inspect) or owner (recover a project without a reachable owner)")
	c.Flags().StringVar(&reason, "reason", "", "why access is needed (10..500 characters; shown to the project's owners)")
	c.Flags().IntVar(&ttl, "ttl-hours", 4, "lifetime in hours (1..24)")
	return c
}

func cmdToken(a *app) *cobra.Command {
	var subject, tokReason string
	var scopes, projects, sources []string
	var ttl int
	c := &cobra.Command{Use: "token", Short: "Issue, list and revoke API tokens"}
	cr := &cobra.Command{Use: "create", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		var out map[string]any
		req := map[string]any{"subject": subject, "scopes": scopes, "projects": projects, "sources": sources, "ttl_hours": ttl}
		if tokReason != "" {
			req["reason"] = tokReason
		}
		if err := cl.Post(cmd.Context(), "/v1/tokens", req, &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			fmt.Fprintf(w, "token\t%s\nid\t%s\nexpires\t%s\n(shown once; store it in your secret manager; revoke with: stateforensics token revoke %s)\n", out["token"], out["id"], out["expires_at"], out["id"])
		})
		return nil
	}}
	cr.Flags().StringVar(&subject, "subject", "", "subject (default: yourself)")
	cr.Flags().StringVar(&tokReason, "reason", "", "break-glass reason (10..500 characters) when an administrator issues a token for a human subject that is already a project member (max 24 hours, no evidence, export or approvals)")
	cr.Flags().StringSliceVar(&scopes, "scopes", nil, "scopes: read,write,ingest,reconcile,lab,export[,admin]")
	cr.Flags().StringSliceVar(&projects, "projects", nil, "restrict the token to these project ids")
	cr.Flags().StringSliceVar(&sources, "sources", nil, "restrict the token to these source ids of its projects (connector tokens: read the project and ingest only)")
	cr.Flags().IntVar(&ttl, "ttl-hours", 0, "lifetime in hours (default: the server default, 7 days; max: the server maximum, 2160 unless configured lower)")
	var listSubject string
	ls := &cobra.Command{Use: "list", Short: "List your tokens and browser sessions (admins: --subject <s> or '*')", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		path := "/v1/tokens"
		if listSubject != "" {
			path += "?subject=" + url.QueryEscape(listSubject)
		}
		items, err := client.ListAll[map[string]any](cmd.Context(), cl, path)
		if err != nil {
			return err
		}
		out := map[string]any{"items": items}
		a.print(out, func(w io.Writer) {
			for _, t := range items {
				state := "active"
				if t["revoked_at"] != nil {
					state = "revoked"
				}
				kind := "token"
				if k, _ := t["kind"].(string); k != "" {
					kind = k
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%v\texpires %v\t%s\n", t["id"], kind, t["subject"], t["scopes"], t["expires_at"], state)
			}
		})
		return nil
	}}
	ls.Flags().StringVar(&listSubject, "subject", "", "another subject's tokens, or '*' for all (global admins only)")
	rv := &cobra.Command{Use: "revoke TOKEN_ID", Short: "Revoke a token or session (and every token minted with it), effective immediately", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		var out map[string]any
		if err := cl.Post(cmd.Context(), "/v1/tokens/"+url.PathEscape(args[0])+"/revoke", nil, &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) { fmt.Fprintf(w, "revoked\t%s\nat\t%v\n", out["id"], out["revoked_at"]) })
		return nil
	}}
	c.AddCommand(cr, ls, rv)
	return c
}

// paging holds the --limit/--cursor flags of a list command. Without either flag the command
// follows every cursor and prints the whole list; with one it prints a single page and its
// "next" cursor.
type paging struct {
	limit  int
	cursor string
}

func (p *paging) bind(c *cobra.Command) *cobra.Command {
	c.Flags().IntVar(&p.limit, "limit", 0, "page size (capped by the server); prints one page and its next cursor")
	c.Flags().StringVar(&p.cursor, "cursor", "", "opaque cursor from a previous page (\"next\")")
	return c
}

func (p *paging) read(ctx context.Context, cl *client.Client, path string) (client.Page[map[string]any], error) {
	if p.limit > 0 || p.cursor != "" {
		return client.GetPage[map[string]any](ctx, cl, path, p.limit, p.cursor)
	}
	items, err := client.ListAll[map[string]any](ctx, cl, path)
	return client.Page[map[string]any]{Items: items}, err
}

func printNext(w io.Writer, next string) {
	if next != "" {
		fmt.Fprintf(w, "next\t%s\n", next)
	}
}

// ---------------------------------------------------------------- sources

func (a *app) sourceID(ctx context.Context, cl *client.Client, project, nameOrID string) (string, error) {
	type src struct {
		ID   string `json:"id"`
		Spec struct {
			SourceID string `json:"sourceId"`
		} `json:"spec"`
	}
	all, err := client.ListAll[src](ctx, cl, client.P(project, "sources"))
	if err != nil {
		return "", err
	}
	for _, s := range all {
		if s.ID == nameOrID || s.Spec.SourceID == nameOrID {
			return s.ID, nil
		}
	}
	return "", service.NotFound()
}

func cmdSource(a *app) *cobra.Command {
	var spec string
	c := &cobra.Command{Use: "source", Short: "Onboard read-only sources"}
	validate := &cobra.Command{Use: "validate", Short: "Register (if new) and validate a source spec read-only", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var sp map[string]any
		if err := readSpec(spec, &sp); err != nil {
			return err
		}
		name, _ := sp["sourceId"].(string)
		id, err := a.sourceID(ctx, cl, p, name)
		if err != nil {
			var created map[string]any
			if err := cl.Post(ctx, client.P(p, "sources"), sp, &created); err != nil {
				return err
			}
			id = created["id"].(string)
		}
		var d map[string]any
		if err := cl.Post(ctx, client.P(p, "sources", id, "validate"), nil, &d); err != nil {
			return err
		}
		d["source"] = id
		a.print(d, func(w io.Writer) {
			fmt.Fprintf(w, "source\t%s (%s)\nfields\t%v\npartitions\t%v\nsample\t%v\npii preview\t%v\n", id, name, d["fields"], d["partitions"], d["sample_count"], d["pii_preview"])
			if ws, ok := d["warnings"].([]any); ok {
				for _, x := range ws {
					fmt.Fprintf(w, "warning\t%v\n", x)
				}
			}
			fmt.Fprintln(w, "next\tstateforensics source approve "+name)
		})
		return nil
	}}
	validate.Flags().StringVar(&spec, "spec", "source.yaml", "SourceSpec v1 file (YAML or JSON)")
	approve := &cobra.Command{Use: "approve SOURCE", Args: cobra.ExactArgs(1), Short: "Record source-owner approval of the declared read scopes", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		id, err := a.sourceID(ctx, cl, p, args[0])
		if err != nil {
			return err
		}
		var out map[string]any
		if err := cl.Post(ctx, client.P(p, "sources", id, "approve"), nil, &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) { fmt.Fprintf(w, "approved\t%s by %v\n", id, out["approved_by"]) })
		return nil
	}}
	var srcPaging paging
	list := srcPaging.bind(&cobra.Command{Use: "list", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		pg, err := srcPaging.read(cmd.Context(), cl, client.P(p, "sources"))
		if err != nil {
			return err
		}
		a.print(pg, func(w io.Writer) {
			fmt.Fprintln(w, "ID\tSOURCE\tADAPTER\tSTATE\tAPPROVED\tCOMPLETENESS")
			for _, s := range pg.Items {
				sp, _ := s["spec"].(map[string]any)
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%v\t%s\n", s["id"], sp["sourceId"], sp["adapter"], s["state"], s["approved"], s["completeness"])
			}
			printNext(w, pg.Next)
		})
		return nil
	}})
	var partition, to, cursor string
	checkpoint := &cobra.Command{Use: "checkpoint", Short: "Inspect or reset ingestion checkpoints"}
	reset := &cobra.Command{Use: "reset SOURCE", Args: cobra.ExactArgs(1),
		Short: "Reset a partition checkpoint to the start (re-read) or to a cursor (a forward skip opens a gap); needs source.approve and ops.write",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.conn(ctx)
			if err != nil {
				return err
			}
			p, err := a.proj()
			if err != nil {
				return err
			}
			id, err := a.sourceID(ctx, cl, p, args[0])
			if err != nil {
				return err
			}
			body := map[string]any{"partition": partition, "to": to}
			if cursor != "" {
				body["cursor"] = cursor
			}
			var out map[string]any
			if err := cl.Post(ctx, client.P(p, "sources", id, "checkpoints", "reset"), body, &out); err != nil {
				return err
			}
			a.print(out, func(w io.Writer) {
				cp, _ := out["checkpoint"].(map[string]any)
				fmt.Fprintf(w, "partition\t%s\ncursor\t%v\nchanged\t%v\n", partition, cp["cursor"], out["changed"])
				if g, ok := out["gap"].(map[string]any); ok {
					fmt.Fprintf(w, "gap\t%v (%v..%v): the skipped range was never read\n", g["id"], g["from"], g["to"])
				}
			})
			return nil
		}}
	reset.Flags().StringVar(&partition, "partition", "", "partition (see the source's checkpoints)")
	reset.Flags().StringVar(&to, "to", "start", "start | cursor")
	reset.Flags().StringVar(&cursor, "cursor", "", "target cursor with --to cursor (stream offset or page URL)")
	_ = reset.MarkFlagRequired("partition")
	checkpoint.AddCommand(reset)
	c.AddCommand(validate, approve, list, checkpoint)
	return c
}

func cmdSnapshot(a *app) *cobra.Command {
	var src string
	c := &cobra.Command{Use: "snapshot", Short: "Pull snapshots / stream pages from approved sources"}
	pull := &cobra.Command{Use: "pull", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		id, err := a.sourceID(ctx, cl, p, src)
		if err != nil {
			return err
		}
		var job client.Job
		if err := cl.PostIdem(ctx, client.P(p, "sources", id, "snapshot"), map[string]any{}, &job, ""); err != nil {
			return err
		}
		if job, err = cl.Wait(ctx, job.ID); err != nil {
			return err
		}
		if job.State != "SUCCEEDED" {
			return &service.Error{Code: orDefault(job.ErrorCode, service.CodeInternal), Status: 500, Message: job.Error}
		}
		var res struct {
			Batch        map[string]any `json:"batch"`
			Gaps         []any          `json:"gaps"`
			Completeness string         `json:"completeness"`
		}
		_ = json.Unmarshal(job.Result, &res)
		a.print(res, func(w io.Writer) {
			b := res.Batch
			fmt.Fprintf(w, "batch\t%v (revision %v)\naccepted\t%v\nquarantined\t%v\nduplicates\t%v\nconflicts\t%v\ngaps\t%d\ncompleteness\t%s\ninput digest\t%v\n",
				b["id"], b["revision"], b["accepted"], b["quarantined"], b["duplicates"], b["conflicts"], len(res.Gaps), res.Completeness, b["input_digest"])
		})
		if len(res.Gaps) > 0 {
			return &exitError{code: 4, msg: "source has gaps: results for affected rules will be SOURCE_GAP / inconclusive"}
		}
		return nil
	}}
	pull.Flags().StringVar(&src, "source", "", "source id or sourceId")
	_ = pull.MarkFlagRequired("source")
	c.AddCommand(pull)
	return c
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// ---------------------------------------------------------------- rules / reconcile

func (a *app) applyRules(ctx context.Context, cl *client.Client, p, path string, approve bool) (map[string]any, error) {
	var doc map[string]any
	if err := readSpec(path, &doc); err != nil {
		return nil, err
	}
	var pg struct {
		Items []map[string]any `json:"items"`
	}
	if err := cl.Get(ctx, client.P(p, "rulesets"), &pg); err != nil {
		return nil, err
	}
	var rs map[string]any
	if err := cl.Post(ctx, client.P(p, "rulesets"), doc, &rs); err != nil {
		return nil, err
	}
	// Reuse an identical, already approved version instead of piling up drafts. The server
	// numbers every version and the rule hash covers that number, so versions are compared by
	// their spec without it.
	for _, old := range pg.Items {
		if old["name"] == rs["name"] && old["status"] == "approved" && sameRuleSpec(old["spec"], rs["spec"]) {
			return old, nil
		}
	}
	if approve {
		if err := cl.Post(ctx, client.P(p, "rulesets", rs["id"].(string), "approve"), nil, &rs); err != nil {
			return rs, err
		}
	}
	return rs, nil
}

// sameRuleSpec reports whether two rule set specs are equal apart from their version number.
func sameRuleSpec(a, b any) bool {
	am, ok1 := a.(map[string]any)
	bm, ok2 := b.(map[string]any)
	if !ok1 || !ok2 {
		return false
	}
	strip := func(m map[string]any) string {
		c := make(map[string]any, len(m))
		for k, v := range m {
			if k != "version" {
				c[k] = v
			}
		}
		j, _ := json.Marshal(c)
		return string(j)
	}
	return strip(am) == strip(bm)
}

func cmdRules(a *app) *cobra.Command {
	var spec string
	c := &cobra.Command{Use: "rules", Short: "Versioned mappings, authorities and invariants"}
	apply := &cobra.Command{Use: "apply", Short: "Create a new rule set version (draft)", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		rs, err := a.applyRules(cmd.Context(), cl, p, spec, false)
		if err != nil {
			return err
		}
		a.print(rs, func(w io.Writer) {
			fmt.Fprintf(w, "ruleset\t%s v%v\nstatus\t%s\nhash\t%s\n", rs["id"], rs["version"], rs["status"], rs["hash"])
		})
		return nil
	}}
	apply.Flags().StringVar(&spec, "spec", "rules.yaml", "rules file")
	approve := &cobra.Command{Use: "approve RULESET_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var rs map[string]any
		if err := cl.Post(cmd.Context(), client.P(p, "rulesets", args[0], "approve"), nil, &rs); err != nil {
			return err
		}
		a.print(rs, func(w io.Writer) { fmt.Fprintf(w, "approved\t%s by %v\n", rs["id"], rs["approved_by"]) })
		return nil
	}}
	c.AddCommand(apply, approve)
	c.AddCommand(cmdRuleComponents(a)...)
	return c
}

type summary struct {
	ByCategory map[string]int `json:"by_category"`
	Incomplete []string       `json:"incomplete_sources"`
	Entities   int            `json:"entities"`
}

func cmdReconcile(a *app) *cobra.Command {
	var spec, rulesetID, cutoff, knownAt, failOn, key string
	var noWait bool
	c := &cobra.Command{Use: "reconcile", Short: "Run reconciliation campaigns"}
	run := &cobra.Command{Use: "run", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		if rulesetID == "" {
			rs, err := a.applyRules(ctx, cl, p, spec, a.local())
			if err != nil {
				return err
			}
			rulesetID = rs["id"].(string)
		}
		var job client.Job
		req := map[string]any{"ruleset_id": rulesetID, "cutoff": cutoff}
		if knownAt != "" {
			req["known_at"] = knownAt
		}
		if err := cl.PostIdem(ctx, client.P(p, "reconciliations"), req, &job, key); err != nil {
			return err
		}
		if noWait {
			a.print(job, func(w io.Writer) { fmt.Fprintf(w, "job\t%s\nkind\t%s\nstate\t%s\n", job.ID, job.Kind, job.State) })
			return nil
		}
		if job, err = cl.Wait(ctx, job.ID); err != nil {
			return err
		}
		if job.State != "SUCCEEDED" {
			return &service.Error{Code: orDefault(job.ErrorCode, service.CodeInternal), Status: 500, Message: job.Error}
		}
		var res struct {
			ReconciliationID string `json:"reconciliation_id"`
		}
		_ = json.Unmarshal(job.Result, &res)
		var rec map[string]any
		if err := cl.Get(ctx, client.P(p, "reconciliations", res.ReconciliationID), &rec); err != nil {
			return err
		}
		var sm summary
		b, _ := json.Marshal(rec["summary"])
		_ = json.Unmarshal(b, &sm)
		a.print(rec, func(w io.Writer) {
			fmt.Fprintf(w, "reconciliation\t%s\nstate\t%s\ncutoff\t%s\nevents\t%v\nentities\t%v\ndigest\t%s\n", rec["id"], rec["state"], rec["cutoff"], rec["event_count"], rec["entity_count"], rec["digest"])
			cats := make([]string, 0, len(sm.ByCategory))
			for k := range sm.ByCategory {
				cats = append(cats, k)
			}
			sort.Strings(cats)
			for _, k := range cats {
				fmt.Fprintf(w, "  %s\t%d\n", k, sm.ByCategory[k])
			}
			if len(sm.Incomplete) > 0 {
				fmt.Fprintf(w, "incomplete sources\t%v (never reported as consistent)\n", sm.Incomplete)
			}
		})
		return gate(sm, failOn)
	}}
	run.Flags().StringVar(&spec, "spec", "rules.yaml", "rules file (creates/approves a version in local mode)")
	run.Flags().StringVar(&rulesetID, "ruleset", "", "existing approved rule set id (instead of --spec)")
	run.Flags().StringVar(&cutoff, "cutoff", "", "evaluation instant, RFC 3339 (default now)")
	run.Flags().StringVar(&knownAt, "known-at", "", "knowledge time, RFC 3339 (default now): use only what was read by then, e.g. --known-at = --cutoff for a historical re-run")
	run.Flags().StringVar(&failOn, "fail-on", "confirmed", "gate: confirmed|possible|none")
	run.Flags().StringVar(&key, "idempotency-key", "", "idempotency key")
	run.Flags().BoolVar(&noWait, "no-wait", false, "print the submitted job and return without waiting (no gate)")
	c.AddCommand(run, cmdReconcileResume(a), cmdReconcileReview(a))
	return c
}

// gate maps a summary to exit codes: 3 confirmed (or possible) mismatch under the gate,
// 4 incomplete/pending/ambiguous/unknown, 0 otherwise.
func gate(sm summary, failOn string) error {
	n := sm.ByCategory
	if failOn != "none" && n["CONFIRMED_MISMATCH"] > 0 {
		return &exitError{code: 3, msg: fmt.Sprintf("gate: %d confirmed mismatch(es)", n["CONFIRMED_MISMATCH"])}
	}
	if failOn == "possible" && n["POSSIBLE_MISMATCH"] > 0 {
		return &exitError{code: 3, msg: "gate: possible mismatches"}
	}
	inconclusive := n["PENDING_WINDOW"] + n["AMBIGUOUS_IDENTITY"] + n["SOURCE_GAP"] + n["UNKNOWN_RULE"] + n["INFRA_ERROR"] + n["POSSIBLE_MISMATCH"]
	if inconclusive > 0 || len(sm.Incomplete) > 0 {
		return &exitError{code: 4, msg: fmt.Sprintf("inconclusive: %d finding(s) pending/ambiguous/gap/unknown; incomplete sources %v", inconclusive, sm.Incomplete)}
	}
	return nil
}

func cmdStatus(a *app) *cobra.Command {
	return &cobra.Command{Use: "status ID", Args: cobra.ExactArgs(1), Short: "Status of a job or reconciliation", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		var out map[string]any
		if strings.HasPrefix(args[0], "job_") {
			err = cl.Get(ctx, "/v1/jobs/"+args[0], &out)
		} else {
			p, perr := a.proj()
			if perr != nil {
				return perr
			}
			err = cl.Get(ctx, client.P(p, "reconciliations", args[0], "coverage"), &out)
		}
		if err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			for _, k := range []string{"id", "kind", "state", "error", "reconciliation_id", "cutoff", "events", "entities", "digest"} {
				if v, ok := out[k]; ok && v != "" {
					fmt.Fprintf(w, "%s\t%v\n", k, v)
				}
			}
		})
		return nil
	}}
}

var statusAlias = map[string]string{"confirmed": "CONFIRMED_MISMATCH", "possible": "POSSIBLE_MISMATCH", "pending": "PENDING_WINDOW", "ambiguous": "AMBIGUOUS_IDENTITY",
	"gap": "SOURCE_GAP", "expected": "EXPECTED_DIFFERENCE", "unknown": "UNKNOWN_RULE", "matched": "MATCHED"}

func cmdFindings(a *app) *cobra.Command {
	var status string
	var fPaging paging
	c := &cobra.Command{Use: "findings [RECONCILIATION_ID]", Short: "List findings (non-matched results) of the project or one reconciliation", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		path := client.P(p, "findings")
		if len(args) == 1 {
			path = client.P(p, "reconciliations", args[0], "findings")
		}
		if status != "" {
			cat := statusAlias[strings.ToLower(status)]
			if cat == "" {
				cat = strings.ToUpper(status)
			}
			path += "?category=" + cat
		}
		pg, err := fPaging.read(ctx, cl, path)
		if err != nil {
			return err
		}
		a.print(pg, func(w io.Writer) {
			fmt.Fprintln(w, "FINDING\tCATEGORY\tENTITY\tRULE\tSEVERITY\tREV")
			for _, f := range pg.Items {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%v\n", f["id"], f["category"], f["logical_id"], f["rule_id"], f["severity"], f["revision"])
			}
			printNext(w, pg.Next)
		})
		return nil
	}}
	c.Flags().StringVar(&status, "status", "", "confirmed|possible|pending|ambiguous|gap|expected|unknown|matched")
	fPaging.bind(c)
	return c
}

func cmdFinding(a *app) *cobra.Command {
	return &cobra.Command{Use: "finding FINDING_ID", Args: cobra.ExactArgs(1), Short: "Show one finding: category, rule, values, evidence references and revision", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var f map[string]any
		if err := cl.Get(ctx, client.P(p, "findings", args[0]), &f); err != nil {
			return err
		}
		a.print(f, func(w io.Writer) {
			for _, k := range []string{"id", "category", "status", "logical_id", "entity_type", "rule_id", "severity", "revision", "reconciliation_id", "superseded"} {
				if v, ok := f[k]; ok {
					fmt.Fprintf(w, "%s\t%v\n", k, v)
				}
			}
		})
		return nil
	}}
}

func cmdCancel(a *app) *cobra.Command {
	return &cobra.Command{Use: "cancel JOB_ID", Args: cobra.ExactArgs(1), Short: "Cancel a queued or running job (idempotent)", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		var j client.Job
		if err := cl.Post(ctx, "/v1/jobs/"+url.PathEscape(args[0])+"/cancel", nil, &j); err != nil {
			return err
		}
		a.print(j, func(w io.Writer) { fmt.Fprintf(w, "job\t%s\nstate\t%s\n", j.ID, j.State) })
		return nil
	}}
}

// ---------------------------------------------------------------- investigate / recovery

func cmdExplain(a *app) *cobra.Command {
	var useAI bool
	c := &cobra.Command{Use: "explain FINDING_ID", Args: cobra.ExactArgs(1), Short: "Evidence graph, timeline and evidence-classed hypotheses", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var inv struct {
			ID         string          `json:"id"`
			Hypotheses json.RawMessage `json:"hypotheses"`
			Impact     json.RawMessage `json:"impact"`
			RejectedAI json.RawMessage `json:"rejected_ai"`
			AIUsed     bool            `json:"ai_used"`
		}
		if err := cl.Post(ctx, client.P(p, "findings", args[0], "investigate"), map[string]any{"use_ai": useAI}, &inv); err != nil {
			return err
		}
		var hyps []struct {
			Kind      string   `json:"kind"`
			Class     string   `json:"evidence_class"`
			Statement string   `json:"statement"`
			Origin    string   `json:"origin"`
			Missing   []string `json:"missing_evidence"`
		}
		_ = json.Unmarshal(inv.Hypotheses, &hyps)
		a.print(inv, func(w io.Writer) {
			fmt.Fprintf(w, "investigation\t%s (ai used: %v)\n", inv.ID, inv.AIUsed)
			for _, h := range hyps {
				fmt.Fprintf(w, "[%s]\t%s\t%s (%s)\n", h.Class, h.Kind, h.Statement, h.Origin)
				for _, m := range h.Missing {
					fmt.Fprintf(w, "\t  missing:\t%s\n", m)
				}
			}
			fmt.Fprintf(w, "impact\t%s\n", inv.Impact)
		})
		return nil
	}}
	c.Flags().BoolVar(&useAI, "ai", false, "include grounded AI proposals (project must enable AI)")
	return c
}

func printPlan(a *app, plan map[string]any) {
	a.print(plan, func(w io.Writer) {
		fmt.Fprintf(w, "plan\t%s\nverdict\t%s\nstate\t%s\nselected\t%v\nexpires\t%v\n", plan["id"], plan["verdict"], plan["state"], plan["selected"], plan["expires_at"])
		var cands []struct {
			ID      string `json:"id"`
			Actions []struct {
				Kind    string `json:"kind"`
				Adapter string `json:"adapter"`
				Logical string `json:"logical_id"`
			} `json:"actions"`
			Reasons []string `json:"reasons"`
		}
		b, _ := json.Marshal(plan["candidates"])
		_ = json.Unmarshal(b, &cands)
		for _, c := range cands {
			for _, ac := range c.Actions {
				fmt.Fprintf(w, "candidate %s\t%s via %s on %s\n", c.ID, ac.Kind, ac.Adapter, ac.Logical)
			}
		}
		b, _ = json.Marshal(plan["rejected"])
		var rej []struct {
			ID      string   `json:"id"`
			Reasons []string `json:"reasons"`
		}
		_ = json.Unmarshal(b, &rej)
		for _, r := range rej {
			fmt.Fprintf(w, "rejected %s\t%s\n", r.ID, strings.Join(r.Reasons, "; "))
		}
		fmt.Fprintf(w, "warning\t%v\n", plan["live_state_warning"])
	})
}

func verdictExit(v string) error {
	switch v {
	case "LAB_VERIFIED", "MODEL_ONLY":
		return nil
	case "FAILED":
		return &exitError{code: 3, msg: "verdict FAILED"}
	case "POLICY_DENIED":
		return &exitError{code: 2, msg: "verdict POLICY_DENIED"}
	}
	return &exitError{code: 4, msg: "verdict " + v}
}

func cmdPlan(a *app) *cobra.Command {
	return &cobra.Command{Use: "plan FINDING_ID", Args: cobra.ExactArgs(1), Short: "Synthesize typed recovery candidates and run the reference model", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var plan map[string]any
		if err := cl.Post(ctx, client.P(p, "findings", args[0], "recovery-plans"), nil, &plan); err != nil {
			return err
		}
		printPlan(a, plan)
		return verdictExit(fmt.Sprint(plan["verdict"]))
	}}
}

func cmdApprove(a *app) *cobra.Command {
	var reject, finding bool
	var scope, comment string
	c := &cobra.Command{Use: "approve PLAN_ID | --finding FINDING_ID", Args: cobra.ExactArgs(1), Short: "Record a reviewer decision for lab rehearsal or export (plan), or for export (finding)", RunE: func(cmd *cobra.Command, args []string) error {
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
		path := client.P(p, "recovery-plans", args[0], "approvals")
		if finding {
			// A finding approval is always an export approval.
			path, scope = client.P(p, "findings", args[0], "approvals"), "export"
		}
		var out map[string]any
		if err := cl.Post(ctx, path, map[string]any{"decision": d, "scope": scope, "comment": comment}, &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			fmt.Fprintf(w, "approval\t%s\ndecision\t%s\nscope\t%s\nexpires\t%v\n", out["id"], out["decision"], out["scope"], out["expires_at"])
		})
		return nil
	}}
	c.Flags().BoolVar(&reject, "reject", false, "reject instead of approve")
	c.Flags().BoolVar(&finding, "finding", false, "the argument is a finding id: record an export approval on the finding")
	c.Flags().StringVar(&scope, "scope", "lab_rehearsal", "lab_rehearsal|export")
	c.Flags().StringVar(&comment, "comment", "", "review comment")
	return c
}

func cmdRehearse(a *app) *cobra.Command {
	var profile string
	c := &cobra.Command{Use: "rehearse PLAN_ID", Args: cobra.ExactArgs(1), Short: "Rehearse the approved plan in the isolated lab", RunE: func(cmd *cobra.Command, args []string) error {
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
		if err := cl.PostIdem(ctx, client.P(p, "recovery-plans", args[0], "lab-rehearse"), map[string]any{"profile": profile}, &job, ""); err != nil {
			return err
		}
		if job, err = cl.Wait(ctx, job.ID); err != nil {
			return err
		}
		if job.State != "SUCCEEDED" {
			return &service.Error{Code: orDefault(job.ErrorCode, service.CodeInternal), Status: 500, Message: job.Error}
		}
		var trials struct {
			Items []map[string]any `json:"items"`
		}
		if err := cl.Get(ctx, client.P(p, "recovery-plans", args[0], "trials"), &trials); err != nil {
			return err
		}
		var res struct {
			TrialID string `json:"trial_id"`
			Verdict string `json:"verdict"`
		}
		_ = json.Unmarshal(job.Result, &res)
		var trial map[string]any
		for _, t := range trials.Items {
			if t["id"] == res.TrialID {
				trial = t
			}
		}
		a.print(trial, func(w io.Writer) {
			fmt.Fprintf(w, "trial\t%s\nprofile\t%v\nverdict\t%s\n", res.TrialID, trial["profile"], res.Verdict)
			var checks []struct {
				Name   string `json:"name"`
				Passed bool   `json:"passed"`
				Detail string `json:"detail"`
			}
			b, _ := json.Marshal(trial["checks"])
			_ = json.Unmarshal(b, &checks)
			for _, c := range checks {
				fmt.Fprintf(w, "  %s\t%s\t%s\n", map[bool]string{true: "pass", false: "FAIL"}[c.Passed], c.Name, c.Detail)
			}
		})
		return verdictExit(res.Verdict)
	}}
	c.Flags().StringVar(&profile, "profile", "", "lab profile (default compose-demo@1)")
	return c
}

func cmdVerify(a *app) *cobra.Command {
	return &cobra.Command{Use: "verify-current-state PLAN_ID", Args: cobra.ExactArgs(1), Short: "Read-only re-reconciliation of the plan targets against current data", RunE: func(cmd *cobra.Command, args []string) error {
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
		if err := cl.Post(ctx, client.P(p, "recovery-plans", args[0], "verify-current-state"), nil, &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			fmt.Fprintf(w, "status\t%s\nreason\t%v\nsnapshot\t%s\nnote\t%s\n", out["status"], orEmpty(out["reason"]), out["snapshot_digest"], out["note"])
		})
		// Exit 0: VERIFIED_CURRENT_STATE; 3: a target invariant still fails (reason
		// STILL_MISMATCHED); 4: PARTIAL or UNKNOWN for any other reason.
		switch {
		case out["status"] == "VERIFIED_CURRENT_STATE":
			return nil
		case out["reason"] == "STILL_MISMATCHED":
			return &exitError{code: 3, msg: "mismatch still present"}
		}
		return &exitError{code: 4, msg: fmt.Sprintf("%v (%v)", out["status"], orEmpty(out["reason"]))}
	}}
}

func cmdExport(a *app) *cobra.Command {
	var out string
	c := &cobra.Command{Use: "export PLAN_ID|FINDING_ID", Args: cobra.ExactArgs(1), Short: "Export a signed Forensic Case Bundle", RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		cl, err := a.conn(ctx)
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		path := client.P(p, "findings", args[0], "export")
		if strings.HasPrefix(args[0], "plan_") {
			path = client.P(p, "recovery-plans", args[0], "export")
		}
		var b map[string]any
		if err := cl.Post(ctx, path, nil, &b); err != nil {
			return err
		}
		var zip []byte
		if err := cl.Do(ctx, "GET", client.P(p, "bundles", b["id"].(string), "download"), nil, &zip, nil); err != nil {
			return err
		}
		if out == "" {
			out = b["case_id"].(string) + ".zip"
		}
		if err := os.WriteFile(out, zip, 0o600); err != nil {
			return err
		}
		b["file"] = out
		a.print(b, func(w io.Writer) {
			fmt.Fprintf(w, "bundle\t%s\ncase\t%s\nfile\t%s (%d bytes)\nsha256\t%s\nsigner\t%s\n", b["id"], b["case_id"], out, len(zip), b["artifact_ref"], b["signer"])
		})
		return nil
	}}
	c.Flags().StringVar(&out, "out", "", "output file (default <case-id>.zip)")
	return c
}

func cmdDetokenize(a *app) *cobra.Command {
	return &cobra.Command{Use: "detokenize TOKEN...", Args: cobra.MinimumNArgs(1), Short: "Reverse identifier tokens (idt_...) from this project's bundles with the project key", RunE: func(cmd *cobra.Command, args []string) error {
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
			Identifiers map[string]string `json:"identifiers"`
			Unresolved  []string          `json:"unresolved"`
		}
		if err := cl.Post(ctx, client.P(p, "bundles", "detokenize"), map[string]any{"tokens": args}, &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) {
			for _, t := range args {
				if v, ok := out.Identifiers[t]; ok {
					fmt.Fprintf(w, "%s\t%s\n", t, v)
				} else {
					fmt.Fprintf(w, "%s\t(unresolved)\n", t)
				}
			}
		})
		if len(out.Unresolved) > 0 {
			return &service.Error{Code: service.CodeNotFound, Status: 404, Message: fmt.Sprintf("%d token(s) are not identifier tokens of this project", len(out.Unresolved))}
		}
		return nil
	}}
}

func cmdReplay(a *app) *cobra.Command {
	var trusted []string
	return func() *cobra.Command {
		c := &cobra.Command{Use: "replay CASE.zip", Args: cobra.ExactArgs(1), Short: "Verify a bundle and re-derive its finding offline (no server, no network, no model)", RunE: func(cmd *cobra.Command, args []string) error {
			zip, err := os.ReadFile(args[0])
			if err != nil {
				return service.Invalid("%v", err)
			}
			keys := append([]string{}, trusted...)
			if b, err := os.ReadFile(filepath.Join(a.dataDir, "keys", "bundle-signing.json")); err == nil {
				var k struct {
					PublicKey string `json:"public_key"`
				}
				if json.Unmarshal(b, &k) == nil && k.PublicKey != "" {
					keys = append(keys, k.PublicKey)
				}
			}
			eng := engine.New()
			eng.Bin = sfrt.EngineBin()
			res, err := service.ReplayBundle(cmd.Context(), eng.Call, zip, keys)
			if err != nil {
				return err
			}
			a.print(res, func(w io.Writer) {
				fmt.Fprintf(w, "case\t%s\nsignature valid\t%v\nsigner trusted\t%v\nfinding reproduced\t%v (%s)\ngraph digest match\t%v\nfiles\t%d\n", res.CaseID, res.Valid, res.Trusted,
					res.FindingReproduced, res.ReproducedCategory, res.GraphDigestMatch, len(res.Files))
				if res.TableDigestMatch != nil {
					fmt.Fprintf(w, "parquet tables\t%s (digest match %v)\n", strings.Join(res.TablesRead, ","), *res.TableDigestMatch)
				}
				for _, n := range res.Notes {
					fmt.Fprintf(w, "note\t%s\n", n)
				}
			})
			if !res.FindingReproduced || !res.GraphDigestMatch || (res.TableDigestMatch != nil && !*res.TableDigestMatch) {
				return &exitError{code: 3, msg: "replay did not reproduce the case"}
			}
			if !res.Trusted {
				return &exitError{code: 4, msg: "signer not trusted (pass --trusted-key)"}
			}
			return nil
		}}
		c.Flags().StringSliceVar(&trusted, "trusted-key", nil, "trusted ed25519 public key(s), base64")
		return c
	}()
}

func cmdSchedule(a *app) *cobra.Command {
	var rs string
	var interval, budget int
	c := &cobra.Command{Use: "schedule", Short: "Signed, approved, budgeted recurring reconciliations"}
	cr := &cobra.Command{Use: "create", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var out map[string]any
		if err := cl.Post(cmd.Context(), client.P(p, "schedules"), map[string]any{"ruleset_id": rs, "interval_seconds": interval, "budget_runs": budget}, &out); err != nil {
			return err
		}
		a.print(out, nil)
		return nil
	}}
	cr.Flags().StringVar(&rs, "ruleset", "", "approved rule set id")
	cr.Flags().IntVar(&interval, "interval", 3600, "seconds between runs")
	cr.Flags().IntVar(&budget, "budget", 24, "maximum number of runs")
	for _, verb := range []string{"approve", "revoke"} {
		c.AddCommand(&cobra.Command{Use: verb + " SCHEDULE_ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			cl, err := a.conn(cmd.Context())
			if err != nil {
				return err
			}
			p, err := a.proj()
			if err != nil {
				return err
			}
			var out map[string]any
			if err := cl.Post(cmd.Context(), client.P(p, "schedules", args[0], verb), nil, &out); err != nil {
				return err
			}
			a.print(out, nil)
			return nil
		}})
	}
	c.AddCommand(cr)
	return c
}

func cmdCrosswalk(a *app) *cobra.Command {
	var file, reason string
	c := &cobra.Command{Use: "crosswalk", Short: "Identity crosswalk revisions and match-candidate review"}
	add := &cobra.Command{Use: "add", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var entries []map[string]any
		if err := readSpec(file, &entries); err != nil {
			return err
		}
		var out map[string]any
		if err := cl.Post(cmd.Context(), client.P(p, "crosswalk"), map[string]any{"entries": entries, "reason": reason}, &out); err != nil {
			return err
		}
		a.print(out, func(w io.Writer) { fmt.Fprintf(w, "revision\t%v\n", out["revision"]) })
		return nil
	}}
	add.Flags().StringVar(&file, "file", "crosswalk.yaml", "list of entries")
	add.Flags().StringVar(&reason, "reason", "", "change reason")
	review := &cobra.Command{Use: "review CANDIDATE_ID accept|reject", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var out map[string]any
		if err := cl.Post(cmd.Context(), client.P(p, "match-candidates", args[0], "review"), map[string]any{"decision": args[1]}, &out); err != nil {
			return err
		}
		a.print(out, nil)
		return nil
	}}
	c.AddCommand(add, review)
	return c
}

func cmdBackup(a *app) *cobra.Command {
	var out string
	c := &cobra.Command{Use: "backup", Short: "Back up metadata (admin)", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		var b []byte
		if err := cl.Do(cmd.Context(), "GET", "/v1/ops/backup", nil, &b, nil); err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o600)
	}}
	c.Flags().StringVar(&out, "out", "stateforensics-backup.json", "output file")
	return c
}

func cmdRestore(a *app) *cobra.Command {
	var in string
	c := &cobra.Command{Use: "restore", Short: "Restore metadata from a backup (admin)", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		b, err := os.ReadFile(in)
		if err != nil {
			return service.Invalid("%v", err)
		}
		return cl.Do(cmd.Context(), "POST", "/v1/ops/restore", b, nil, nil)
	}}
	c.Flags().StringVar(&in, "in", "stateforensics-backup.json", "backup file")
	return c
}

func cmdAudit(a *app) *cobra.Command {
	c := cmdAuditTrail(a)
	c.AddCommand(cmdAuditVerify(a), cmdAuditAnchor(a))
	return c
}

// cmdAuditVerify verifies the deployment's audit trail (global admin): hash chain, signed
// retention checkpoint and signed head anchors. Exits non-zero unless the status is verified.
func cmdAuditVerify(a *app) *cobra.Command {
	return &cobra.Command{Use: "verify", Short: "Global admins: verify the audit trail against its signed anchors (exit 0 only when verified)", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		var v map[string]any
		if err := cl.Get(cmd.Context(), "/v1/ops/audit/verify", &v); err != nil {
			return err
		}
		a.print(v, func(w io.Writer) {
			fmt.Fprintf(w, "status\t%v\nevents\t%v\nhead seq\t%v\ncheckpoint seq\t%v\nanchored seq\t%v\nunanchored events\t%v\ntrusted anchors\t%v\nuntrusted anchors\t%v\n",
				v["status"], v["events"], v["head_seq"], v["checkpoint_seq"], v["anchored_seq"], v["unanchored_events"], v["anchors"], v["untrusted_anchors"])
			if r, ok := v["reason"]; ok {
				fmt.Fprintf(w, "reason\t%v\n", r)
			}
		})
		if ok, _ := v["ok"].(bool); !ok {
			return service.Conflict("audit trail is %v", v["status"])
		}
		return nil
	}}
}

// cmdAuditAnchor signs the current audit chain head with the deployment key (global admin).
func cmdAuditAnchor(a *app) *cobra.Command {
	return &cobra.Command{Use: "anchor", Short: "Global admins: sign the current audit chain head with the deployment key now", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		var v map[string]any
		if err := cl.Do(cmd.Context(), "POST", "/v1/ops/audit/anchor", nil, &v, nil); err != nil {
			return err
		}
		a.print(v, func(w io.Writer) {
			fmt.Fprintf(w, "seq\t%v\nhash\t%v\nkey id\t%v\ntime\t%v\n", v["seq"], v["hash"], v["key_id"], v["time"])
		})
		return nil
	}}
}

func cmdAuditTrail(a *app) *cobra.Command {
	return &cobra.Command{Use: "audit", Short: "Show the tamper-evident audit trail of the project (verify, anchor: deployment integrity)", RunE: func(cmd *cobra.Command, _ []string) error {
		cl, err := a.conn(cmd.Context())
		if err != nil {
			return err
		}
		p, err := a.proj()
		if err != nil {
			return err
		}
		var pg struct {
			Items []map[string]any `json:"items"`
		}
		if err := cl.Get(cmd.Context(), client.P(p, "audit"), &pg); err != nil {
			return err
		}
		a.print(pg, func(w io.Writer) {
			for _, e := range pg.Items {
				h := fmt.Sprint(e["hash"])
				if len(h) > 12 {
					h = h[:12]
				}
				fmt.Fprintf(w, "%v\t%v\t%v\t%v\t%v\n", e["seq"], e["time"], e["actor"], e["action"], h)
			}
		})
		return nil
	}}
}

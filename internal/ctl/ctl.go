package ctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/utkuozdemir/kapi/api"
	"github.com/utkuozdemir/kapi/internal/config"
)

const (
	exitOK    = 0
	exitErr   = 1
	exitUsage = 2

	defaultAdminURL = "http://localhost:9090"
	defaultTimeout  = 30 * time.Second
)

type usageError struct {
	msg string
}

func (e usageError) Error() string { return e.msg }

func errUsage(format string, args ...any) error {
	return usageError{msg: fmt.Sprintf(format, args...)}
}

type globalOpts struct {
	adminURL string
	asJSON   bool
	timeout  time.Duration
	headers  []string
}

type runner struct {
	client *api.ClientWithResponses
	opts   globalOpts
	stdout io.Writer
}

// Run executes `kapi ctl <args...>` against the Control API.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	opts, rest, showHelp, err := extractGlobalFlags(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "kapi ctl: %v\n\n%s", err, usageText)

		return exitUsage
	}
	if showHelp || len(rest) == 0 {
		if showHelp {
			_, _ = io.WriteString(stdout, usageText)

			return exitOK
		}
		_, _ = io.WriteString(stderr, usageText)

		return exitUsage
	}

	client, err := NewClient(opts.adminURL, opts.timeout, opts.headers, nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "kapi ctl: %v\n", err)

		return exitUsage
	}

	r := runner{client: client, opts: opts, stdout: stdout}
	if err = r.dispatch(ctx, rest); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			_, _ = io.WriteString(stdout, usageText)

			return exitOK
		}
		if ue, ok := errors.AsType[usageError](err); ok {
			_, _ = fmt.Fprintf(stderr, "kapi ctl: %v\n", ue.msg)

			return exitUsage
		}
		_, _ = fmt.Fprintf(stderr, "%v\n", err)

		return exitErr
	}

	return exitOK
}

// extractGlobalFlags pulls global flags from anywhere in args while preserving subcommand flags.
func extractGlobalFlags(args []string) (globalOpts, []string, bool, error) {
	opts := globalOpts{
		adminURL: strings.TrimSpace(os.Getenv("KAPI_ADMIN_URL")),
		timeout:  defaultTimeout,
	}
	if opts.adminURL == "" {
		opts.adminURL = defaultAdminURL
	}

	var rest []string
	showHelp := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i:]...)

			break
		}
		switch {
		case arg == "-h" || arg == "--help":
			showHelp = true
		case arg == "--json":
			opts.asJSON = true
		case strings.HasPrefix(arg, "--admin-url="):
			opts.adminURL = strings.TrimPrefix(arg, "--admin-url=")
		case arg == "--admin-url":
			if i+1 >= len(args) {
				return opts, nil, false, errUsage("--admin-url requires a value")
			}
			i++
			opts.adminURL = args[i]
		case strings.HasPrefix(arg, "--timeout="):
			raw := strings.TrimPrefix(arg, "--timeout=")
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				return opts, nil, false, errUsage("invalid --timeout value %q", raw)
			}
			opts.timeout = d
		case arg == "--timeout":
			if i+1 >= len(args) {
				return opts, nil, false, errUsage("--timeout requires a value")
			}
			i++
			d, err := time.ParseDuration(args[i])
			if err != nil || d <= 0 {
				return opts, nil, false, errUsage("invalid --timeout value %q", args[i])
			}
			opts.timeout = d
		case strings.HasPrefix(arg, "--header="):
			opts.headers = append(opts.headers, strings.TrimPrefix(arg, "--header="))
		case arg == "--header":
			if i+1 >= len(args) {
				return opts, nil, false, errUsage("--header requires a value")
			}
			i++
			opts.headers = append(opts.headers, args[i])
		default:
			rest = append(rest, arg)
		}
	}

	return opts, rest, showHelp, nil
}

func (r runner) dispatch(ctx context.Context, args []string) error {
	switch args[0] {
	case "status":
		return r.cmdStatus(ctx, args[1:])
	case "config":
		return r.cmdConfig(ctx, args[1:])
	case "maintenance":
		return r.cmdMaintenance(ctx, args[1:])
	case "user":
		return r.cmdUser(ctx, args[1:])
	case "client":
		return r.cmdClient(ctx, args[1:])
	case "announcement":
		return r.cmdAnnouncement(ctx, args[1:])
	case "model":
		return r.cmdModel(ctx, args[1:])
	case "request":
		return r.cmdRequest(ctx, args[1:])
	case "activity":
		return r.cmdActivity(ctx, args[1:])
	case "usage":
		return r.cmdUsage(ctx, args[1:])
	default:
		return errUsage("unknown command %q", args[0])
	}
}

func (r runner) checkStatus(status int, body []byte) error {
	if status >= 200 && status < 300 {
		return nil
	}

	return errors.New(formatAPIError(status, body, r.opts.asJSON))
}

func parseAPIDuration(raw string) (string, error) {
	d, err := config.ParseDuration(raw)
	if err != nil || d <= 0 {
		return "", errUsage("duration %q must be positive (e.g. 30m, 2h, 1d)", raw)
	}

	return d.String(), nil
}

func (r runner) cmdStatus(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return errUsage("status takes no arguments")
	}
	resp, err := r.client.GetStatusWithResponse(ctx)
	if err != nil {
		return err
	}
	if err = r.checkStatus(resp.StatusCode(), resp.Body); err != nil {
		return err
	}
	if r.opts.asJSON || resp.JSON200 == nil {
		return writeJSON(r.stdout, resp.Body)
	}

	return writeStatusTable(r.stdout, resp.JSON200)
}

func (r runner) cmdConfig(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return errUsage("config takes no arguments")
	}
	resp, err := r.client.GetConfigWithResponse(ctx)
	if err != nil {
		return err
	}
	if err = r.checkStatus(resp.StatusCode(), resp.Body); err != nil {
		return err
	}

	return writeJSON(r.stdout, resp.Body)
}

func (r runner) cmdMaintenance(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage("maintenance requires 'on' or 'off'")
	}
	switch args[0] {
	case "on":
		fs := pflag.NewFlagSet("maintenance on", pflag.ContinueOnError)
		fs.SetOutput(io.Discard)
		reason := fs.String("reason", "", "Optional maintenance reason")
		if err := fs.Parse(args[1:]); err != nil {
			return errUsage("%v", err)
		}
		if fs.NArg() != 0 {
			return errUsage("usage: maintenance on [--reason <text>]")
		}
		body := api.EnableMaintenanceJSONRequestBody{}
		if fs.Changed("reason") {
			body.Reason = reason
		}
		resp, err := r.client.EnableMaintenanceWithResponse(ctx, body)
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)

	case "off":
		if len(args) > 1 {
			return errUsage("usage: maintenance off")
		}
		resp, err := r.client.DisableMaintenanceWithResponse(ctx)
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)

	default:
		return errUsage("unknown maintenance subcommand %q (expected 'on' or 'off')", args[0])
	}
}

func (r runner) cmdUser(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage("user requires a subcommand: " +
			"access, pause, resume, enforce-budget, reset-budgets, rename, delete")
	}
	switch args[0] {
	case "access":
		return r.cmdUserAccess(ctx, args[1:])
	case "pause":
		return r.cmdUserPause(ctx, args[1:])
	case "resume":
		if len(args) != 2 {
			return errUsage("usage: user resume <user>")
		}
		resp, err := r.client.ResumeUserWithResponse(ctx, args[1])
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)
	case "enforce-budget":
		if len(args) != 4 || (args[3] != "on" && args[3] != "off") {
			return errUsage("usage: user enforce-budget <user> <budget> <on|off>")
		}
		resp, err := r.client.SetBudgetEnforcedWithResponse(ctx, args[1], args[2],
			api.SetBudgetEnforcedJSONRequestBody{Enforced: args[3] == "on"})
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)
	case "reset-budgets":
		if len(args) != 2 {
			return errUsage("usage: user reset-budgets <user>")
		}
		resp, err := r.client.ResetUserBudgetsWithResponse(ctx, args[1])
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)
	case "rename":
		return r.cmdUserRename(ctx, args[1:])
	case "delete":
		if len(args) != 2 {
			return errUsage("usage: user delete <user>")
		}
		resp, err := r.client.DeleteUserWithResponse(ctx, args[1])
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)
	default:
		return errUsage("unknown user subcommand %q", args[0])
	}
}

func (r runner) cmdUserRename(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return errUsage("usage: user rename <user> <name>")
	}
	name := strings.Join(args[1:], " ")
	resp, err := r.client.UpdateUserWithResponse(ctx, args[0], api.UpdateUserJSONRequestBody{Name: &name})
	if err != nil {
		return err
	}

	return r.checkStatus(resp.StatusCode(), resp.Body)
}

func (r runner) cmdUserAccess(ctx context.Context, args []string) error {
	fs := pflag.NewFlagSet("user access", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pool := fs.String("pool", "", "Pool ID")
	duration := fs.String("duration", "", "The longest time until the level ends")
	indefinite := fs.Bool("indefinite", false, "Keep high or top until it is changed")
	if err := fs.Parse(args); err != nil {
		return errUsage("%v", err)
	}
	if fs.NArg() != 2 || *pool == "" {
		return errUsage(
			"usage: user access <user> <low|normal|high|top|exclusive> --pool <id> [--duration <dur> | --indefinite]",
		)
	}
	level := api.AccessLevel(strings.ToLower(fs.Arg(1)))
	if !level.Valid() {
		return errUsage("level must be low, normal, high, top, or exclusive (got %q)", fs.Arg(1))
	}

	body := api.SetAccessLevelJSONRequestBody{Level: level, Pool: *pool}
	if fs.Changed("duration") {
		dur, err := parseAPIDuration(*duration)
		if err != nil {
			return err
		}
		body.Duration = &dur
	}
	if *indefinite {
		body.Indefinite = indefinite
	}
	resp, err := r.client.SetAccessLevelWithResponse(ctx, fs.Arg(0), body)
	if err != nil {
		return err
	}

	return r.checkStatus(resp.StatusCode(), resp.Body)
}

func (r runner) cmdUserPause(ctx context.Context, args []string) error {
	fs := pflag.NewFlagSet("user pause", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dur := fs.String("duration", "", "Pause duration (e.g. 30m, 2h)")
	indef := fs.Bool("indefinite", false, "Pause indefinitely")
	reason := fs.String("reason", "", "Optional pause reason")
	if err := fs.Parse(args); err != nil {
		return errUsage("%v", err)
	}
	if fs.NArg() != 1 {
		return errUsage("usage: user pause <user> (--duration <dur> | --indefinite) [--reason <text>]")
	}
	if (*dur == "") == !*indef {
		return errUsage("specify exactly one of --duration or --indefinite")
	}
	body := api.PauseUserJSONRequestBody{}
	if *dur != "" {
		norm, err := parseAPIDuration(*dur)
		if err != nil {
			return err
		}
		body.Duration = &norm
	}
	if fs.Changed("reason") {
		body.Reason = reason
	}
	resp, err := r.client.PauseUserWithResponse(ctx, fs.Arg(0), body)
	if err != nil {
		return err
	}

	return r.checkStatus(resp.StatusCode(), resp.Body)
}

func (r runner) cmdClient(ctx context.Context, args []string) error {
	if len(args) != 2 || args[0] != "delete" {
		return errUsage("usage: client delete <id>")
	}
	resp, err := r.client.DeleteClientWithResponse(ctx, args[1])
	if err != nil {
		return err
	}

	return r.checkStatus(resp.StatusCode(), resp.Body)
}

func (r runner) cmdAnnouncement(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage("announcement requires a subcommand: list, add, update, delete")
	}
	switch args[0] {
	case "list":
		return r.cmdAnnouncementList(ctx, args[1:])
	case "add":
		body, _, err := parseAnnouncement("announcement add", "<title>", args[1:])
		if err != nil {
			return err
		}
		resp, err := r.client.CreateAnnouncementWithResponse(ctx, body)
		if err != nil {
			return err
		}
		if err = r.checkStatus(resp.StatusCode(), resp.Body); err != nil {
			return err
		}
		if r.opts.asJSON || resp.JSON201 == nil {
			return writeJSON(r.stdout, resp.Body)
		}
		_, err = fmt.Fprintln(r.stdout, resp.JSON201.Id)

		return err
	case "update":
		body, id, err := parseAnnouncement("announcement update", "<id> <title>", args[1:])
		if err != nil {
			return err
		}
		if err = r.keepUnset(ctx, id, &body); err != nil {
			return err
		}
		resp, err := r.client.UpdateAnnouncementWithResponse(ctx, id, body)
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)
	case "delete":
		if len(args) != 2 {
			return errUsage("usage: announcement delete <id>")
		}
		resp, err := r.client.DeleteAnnouncementWithResponse(ctx, args[1])
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)
	default:
		return errUsage("unknown announcement subcommand %q", args[0])
	}
}

// parseAnnouncement returns the announcement, and its ID when the positional arguments begin with one.
func parseAnnouncement(command, positional string, args []string) (api.AnnouncementRequest, string, error) {
	var body api.AnnouncementRequest
	fs := pflag.NewFlagSet(command, pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	text := fs.String("text", "", "Markdown text")
	duration := fs.String("duration", "", "Time until it ends")
	if err := fs.Parse(args); err != nil {
		return body, "", errUsage("%v", err)
	}
	if fs.NArg() != len(strings.Fields(positional)) {
		return body, "", errUsage("usage: %s %s [--text <markdown>] [--duration <dur>]", command, positional)
	}
	body.Title = fs.Arg(fs.NArg() - 1)
	if fs.Changed("text") {
		body.Text = text
	}
	if *duration != "" {
		d, err := config.ParseDuration(*duration)
		if err != nil || d <= 0 {
			return body, "", errUsage("duration %q must be positive (e.g. 30m, 2h, 1d)", *duration)
		}
		body.Until = new(time.Now().Add(d))
	}

	return body, fs.Arg(0), nil
}

// keepUnset fills in the current text and end, because the API replaces the whole announcement.
func (r runner) keepUnset(ctx context.Context, id string, body *api.AnnouncementRequest) error {
	resp, err := r.client.GetStatusWithResponse(ctx)
	if err != nil {
		return err
	}
	if err = r.checkStatus(resp.StatusCode(), resp.Body); err != nil || resp.JSON200 == nil {
		return err
	}
	for _, a := range resp.JSON200.Announcements {
		if a.Id != id {
			continue
		}
		if body.Text == nil {
			body.Text = &a.Text
		}
		if body.Until == nil {
			body.Until = a.Until
		}
	}

	return nil
}

func (r runner) cmdAnnouncementList(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return errUsage("usage: announcement list")
	}
	resp, err := r.client.GetStatusWithResponse(ctx)
	if err != nil {
		return err
	}
	if err = r.checkStatus(resp.StatusCode(), resp.Body); err != nil {
		return err
	}
	if resp.JSON200 == nil {
		return writeJSON(r.stdout, resp.Body)
	}
	if r.opts.asJSON {
		raw, err := json.Marshal(resp.JSON200.Announcements)
		if err != nil {
			return err
		}

		return writeJSON(r.stdout, raw)
	}

	return writeAnnouncements(r.stdout, resp.JSON200.Announcements)
}

func (r runner) cmdModel(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage("model requires a subcommand: allow, deny, access, prune")
	}
	switch args[0] {
	case "allow", "deny":
		return r.cmdModelToggle(ctx, args[0], args[1:])
	case "access":
		if len(args) != 4 {
			return errUsage("usage: model access <user> <model> <allow|deny|inherit>")
		}
		access := api.ModelAccess(strings.ToLower(args[3]))
		switch access {
		case api.ModelAccessAllow, api.ModelAccessDeny, api.ModelAccessInherit:
		default:
			return errUsage("access must be allow, deny, or inherit (got %q)", args[3])
		}
		resp, err := r.client.SetUserModelAccessWithResponse(ctx, api.SetUserModelAccessJSONRequestBody{
			Rules: []api.UserModelAccessRule{{
				User:   args[1],
				Model:  args[2],
				Access: access,
			}},
		})
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)
	case "prune":
		if len(args) != 2 {
			return errUsage("usage: model prune <model>")
		}
		resp, err := r.client.PruneModelWithResponse(ctx, &api.PruneModelParams{Model: args[1]})
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)
	default:
		return errUsage("unknown model subcommand %q", args[0])
	}
}

func (r runner) cmdModelToggle(ctx context.Context, verb string, args []string) error {
	enabled := verb == "allow"
	fs := pflag.NewFlagSet("model "+verb, pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	all := fs.Bool("all", false, "Apply to all discovered models")
	clearOverrides := fs.Bool("clear-overrides", false, "Clear per-user overrides for affected models")
	if err := fs.Parse(args); err != nil {
		return errUsage("%v", err)
	}
	if (*all && fs.NArg() != 0) || (!*all && fs.NArg() != 1) {
		return errUsage("usage: model %s (<model> | --all) [--clear-overrides]", verb)
	}
	body := api.SetModelAccessJSONRequestBody{MemberEnabled: enabled}
	if *all {
		v := true
		body.All = &v
	} else {
		m := fs.Arg(0)
		body.Model = &m
	}
	if *clearOverrides {
		v := true
		body.ClearOverrides = &v
	}
	resp, err := r.client.SetModelAccessWithResponse(ctx, body)
	if err != nil {
		return err
	}

	return r.checkStatus(resp.StatusCode(), resp.Body)
}

func (r runner) cmdRequest(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage("request requires a subcommand: cancel, cancel-running")
	}
	switch args[0] {
	case "cancel":
		if len(args) != 2 {
			return errUsage("usage: request cancel <id>")
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil || id < 1 {
			return errUsage("request id must be a positive integer")
		}
		resp, err := r.client.CancelRequestWithResponse(ctx, id)
		if err != nil {
			return err
		}

		return r.checkStatus(resp.StatusCode(), resp.Body)

	case "cancel-running":
		fs := pflag.NewFlagSet("request cancel-running", pflag.ContinueOnError)
		fs.SetOutput(io.Discard)
		pool := fs.String("pool", "", "Optional pool ID")
		if err := fs.Parse(args[1:]); err != nil {
			return errUsage("%v", err)
		}
		if fs.NArg() != 0 {
			return errUsage("usage: request cancel-running [--pool <id>]")
		}
		var params *api.CancelRunningRequestsParams
		if fs.Changed("pool") {
			g := strings.TrimSpace(*pool)
			if g == "" {
				return errUsage("--pool must not be empty")
			}
			params = &api.CancelRunningRequestsParams{Pool: &g}
		}
		resp, err := r.client.CancelRunningRequestsWithResponse(ctx, params)
		if err != nil {
			return err
		}
		if err = r.checkStatus(resp.StatusCode(), resp.Body); err != nil {
			return err
		}
		if r.opts.asJSON {
			return writeJSON(r.stdout, resp.Body)
		}
		if resp.JSON200 != nil {
			_, err = fmt.Fprintf(r.stdout, "Canceled %d requests\n", resp.JSON200.Canceled)
			return err
		}
		return nil

	default:
		return errUsage("unknown request subcommand %q", args[0])
	}
}

func (r runner) cmdActivity(ctx context.Context, args []string) error {
	if len(args) >= 1 && args[0] == "get" {
		if len(args) != 2 {
			return errUsage("usage: activity get <id>")
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil || id < 1 {
			return errUsage("activity id must be a positive integer")
		}
		resp, err := r.client.GetActivityWithResponse(ctx, id)
		if err != nil {
			return err
		}
		if err = r.checkStatus(resp.StatusCode(), resp.Body); err != nil {
			return err
		}

		return writeJSON(r.stdout, resp.Body)
	}

	if len(args) >= 1 && args[0] == "list" {
		args = args[1:]
	}
	fs := pflag.NewFlagSet("activity", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	user := fs.String("user", "", "Filter by user ID")
	client := fs.String("client", "", "Filter by client ID")
	model := fs.String("model", "", "Filter by model ID")
	kind := fs.String("kind", "", "Filter by model kind")
	endpoint := fs.String("endpoint", "", "Filter by endpoint")
	result := fs.String("result", "", "Filter by result (ok, denied, error)")
	reason := fs.String("reason", "", "Filter by denial or error reason")
	limit := fs.Int("limit", 0, "Maximum events to return")
	if err := fs.Parse(args); err != nil {
		return errUsage("%v", err)
	}
	if fs.NArg() != 0 {
		return errUsage("usage: activity [list] [--user ...] [--model ...] [--result ...] [--limit N]")
	}
	params := &api.ListActivityParams{}
	if *user != "" {
		params.User = user
	}
	if *client != "" {
		params.Client = client
	}
	if *model != "" {
		params.Model = model
	}
	if *kind != "" {
		k := api.ModelKind(*kind)
		params.Kind = &k
	}
	if *endpoint != "" {
		params.Endpoint = endpoint
	}
	if *result != "" {
		res := api.ListActivityParamsResult(*result)
		params.Result = &res
	}
	if *reason != "" {
		params.Reason = reason
	}
	if *limit > 0 {
		params.Limit = limit
	}
	resp, err := r.client.ListActivityWithResponse(ctx, params)
	if err != nil {
		return err
	}
	if err = r.checkStatus(resp.StatusCode(), resp.Body); err != nil {
		return err
	}

	return writeJSON(r.stdout, resp.Body)
}

func (r runner) cmdUsage(ctx context.Context, args []string) error {
	fs := pflag.NewFlagSet("usage", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rng := fs.String("range", "", "Time range: 24h, 7d, 30d")
	groupBy := fs.String("group-by", "", "Group by: user, model, client, kind")
	user := fs.String("user", "", "Filter by user ID")
	shared := fs.Bool("shared", false, "Fetch redacted shared usage report")
	if err := fs.Parse(args); err != nil {
		return errUsage("%v", err)
	}
	if fs.NArg() != 0 {
		return errUsage(
			"usage: usage [--range 6h|24h|7d|30d] [--group-by user|model|client|kind|endpoint] [--user <id>] [--shared]",
		)
	}
	if *shared {
		return r.cmdSharedUsage(ctx, *rng, *user, fs.Changed("user"), fs.Changed("group-by"))
	}
	params := &api.GetUsageParams{}
	if *rng != "" {
		ur := api.UsageRange(*rng)
		params.Range = &ur
	}
	if *groupBy != "" {
		gb := api.UsageGroupBy(*groupBy)
		params.GroupBy = &gb
	}
	if *user != "" {
		params.User = user
	}
	resp, err := r.client.GetUsageWithResponse(ctx, params)
	if err != nil {
		return err
	}
	if err = r.checkStatus(resp.StatusCode(), resp.Body); err != nil {
		return err
	}

	return writeJSON(r.stdout, resp.Body)
}

func (r runner) cmdSharedUsage(
	ctx context.Context,
	rng, user string,
	userChanged, groupByChanged bool,
) error {
	if groupByChanged {
		return errUsage("--group-by is not supported with --shared")
	}
	params := &api.GetSharedUsageParams{}
	if rng != "" {
		ur := api.UsageRange(rng)
		params.Range = &ur
	}
	if userChanged {
		u := strings.TrimSpace(user)
		if u == "" {
			return errUsage("--user must not be empty")
		}
		params.User = &u
	}
	resp, err := r.client.GetSharedUsageWithResponse(ctx, params)
	if err != nil {
		return err
	}
	if err = r.checkStatus(resp.StatusCode(), resp.Body); err != nil {
		return err
	}

	return writeJSON(r.stdout, resp.Body)
}

const usageText = `Usage: kapi ctl [global flags] <command> [args]

Global flags:
  --admin-url <url>   Control API base URL (env: KAPI_ADMIN_URL, default: http://localhost:9090)
  --json              Print raw JSON output
  --timeout <dur>     HTTP request timeout (default: 30s)
  --header <k: v>     Extra HTTP header (repeatable)

Commands:
  status
  config
  maintenance on [--reason <text>] | off
  user access <user> <low|normal|high|top|exclusive> --pool <id> [--duration <dur> | --indefinite]
  user pause <user> (--duration <dur> | --indefinite) [--reason <text>]
  user resume <user>
  user enforce-budget <user> <budget> <on|off>
  user reset-budgets <user>
  user rename <user> <name>
  user delete <user>
  client delete <id>
  announcement list
  announcement add <title> [--text <markdown>] [--duration <dur>]
  announcement update <id> <title> [--text <markdown>] [--duration <dur>]
  announcement delete <id>
  model allow|deny (<model> | --all) [--clear-overrides]
  model access <user> <model> <allow|deny|inherit>
  model prune <model>
  request cancel <id>
  request cancel-running [--pool <id>]
  activity [list] [--user ...] [--client ...] [--model ...] [--kind ...] [--endpoint ...] [--result ...] [--reason ...] [--limit N]
  activity get <id>
  usage [--range 6h|24h|7d|30d] [--group-by user|model|client|kind|endpoint] [--user <id>] [--shared]
`

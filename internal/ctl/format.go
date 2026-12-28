package ctl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/utkuozdemir/kapi/api"
)

func writeJSON(w io.Writer, body []byte) error {
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, bytes.TrimSpace(body), "", "  "); err != nil {
		_, writeErr := fmt.Fprintf(w, "%s\n", strings.TrimSpace(string(body)))

		return writeErr
	}
	pretty.WriteByte('\n')
	_, err := w.Write(pretty.Bytes())

	return err
}

func formatAPIError(status int, body []byte, asJSON bool) string {
	trimmed := strings.TrimSpace(string(body))
	if asJSON && trimmed != "" {
		return trimmed
	}

	var payload api.Error
	if err := json.Unmarshal(body, &payload); err == nil && payload.Error.Message != "" {
		return fmt.Sprintf("HTTP %d: %s", status, payload.Error.Message)
	}
	if trimmed != "" {
		return fmt.Sprintf("HTTP %d: %s", status, trimmed)
	}

	return fmt.Sprintf("HTTP %d", status)
}

func formatAccessLevels(levels *[]api.UserAccessLevel) string {
	if levels == nil {
		return "normal for everyone"
	}

	parts := make([]string, 0, len(*levels))
	for _, al := range *levels {
		part := fmt.Sprintf("%s for %s", al.Level, al.UserName)
		if al.Until != nil {
			part += fmt.Sprintf(" (until %s)", al.Until.Local().Format("2006-01-02 15:04"))
		}
		parts = append(parts, part)
	}

	return strings.Join(parts, ", ")
}

func writeStatusPools(w io.Writer, st *api.Status) {
	_, _ = fmt.Fprintln(w, "Pools:")
	for _, p := range st.Pools {
		slots := fmt.Sprintf("%d active", p.Concurrency.InFlight)
		if p.Concurrency.Max > 0 {
			slots = fmt.Sprintf(
				"%d active (counted %d / %d)",
				p.Concurrency.InFlight,
				p.Concurrency.Counted,
				p.Concurrency.Max,
			)
		}
		if p.QueuedRequests != nil && *p.QueuedRequests > 0 {
			slots = fmt.Sprintf("%s, %d queued", slots, *p.QueuedRequests)
		}
		_, _ = fmt.Fprintf(w, "  - %s (%s): %s, %s\n", p.Name, p.Id, formatAccessLevels(p.AccessLevels), slots)
	}
}

// formatUserAccess returns the access of a user, with the pool when there are several.
func formatUserAccess(pools []api.UserPoolAccess) string {
	if len(pools) == 1 {
		return string(pools[0].Access)
	}

	parts := make([]string, 0, len(pools))
	for _, p := range pools {
		parts = append(parts, fmt.Sprintf("%s: %s", p.Pool, p.Access))
	}

	return strings.Join(parts, ", ")
}

func writeStatusTable(w io.Writer, st *api.Status) error {
	_, _ = fmt.Fprintf(w, "kapi %s\n", st.Version)
	if st.Maintenance.Enabled {
		reason := ""
		if st.Maintenance.Reason != nil && *st.Maintenance.Reason != "" {
			reason = " (" + *st.Maintenance.Reason + ")"
		}
		_, _ = fmt.Fprintf(w, "Maintenance: ON%s\n", reason)
	} else {
		_, _ = fmt.Fprintln(w, "Maintenance: off")
	}

	writeStatusPools(w, st)

	_, _ = fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "UPSTREAM\tPOOL\tTYPE\tHEALTH\tMODELS\tMEMORY")
	if err := writeUpstreamsRows(tw, st.Upstreams); err != nil {
		return err
	}

	_, _ = fmt.Fprintln(w)
	tw = tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "USER\tROLE\tACCESS\tCLIENTS\tREQUESTS")
	for _, u := range st.Users {
		_, _ = fmt.Fprintf(
			tw,
			"%s\t%s\t%s\t%d\t%d\n",
			u.Id,
			u.Role,
			formatUserAccess(u.Pools),
			len(u.Clients),
			u.SessionRequests,
		)
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	_, _ = fmt.Fprintln(w)
	tw = tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "MODEL\tKIND\tMEMBERS\tRUNTIME")
	for _, m := range st.Models {
		kind := "-"
		if m.Kind != nil {
			kind = string(*m.Kind)
		}
		access := "admin-only"
		if m.MemberEnabled {
			access = "enabled"
		}
		rt := "-"
		if m.Runtime != nil {
			rt = string(m.Runtime.State)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", m.Id, kind, access, rt)
	}

	return tw.Flush()
}

func writeUpstreamsRows(tw *tabwriter.Writer, upstreams []api.Upstream) error {
	for _, u := range upstreams {
		health := "offline"
		if u.Healthy {
			health = "healthy"
		}
		models := "-"
		if u.ModelCount != nil {
			models = strconv.Itoa(*u.ModelCount)
		}
		_, _ = fmt.Fprintf(
			tw,
			"%s\t%s\t%s\t%s\t%s\t%s\n",
			u.Id,
			u.Pool,
			u.Type,
			health,
			models,
			formatUpstreamMem(u.Runtime),
		)
	}

	return tw.Flush()
}

func formatUpstreamMem(rt *api.UpstreamRuntime) string {
	if rt == nil {
		return "-"
	}
	switch {
	case rt.Error != nil && *rt.Error != "":
		return "error"
	case rt.MemoryUsedBytes != nil && rt.MemoryLimitBytes != nil:
		return fmt.Sprintf(
			"%.1f / %.1f GiB",
			float64(*rt.MemoryUsedBytes)/(1<<30),
			float64(*rt.MemoryLimitBytes)/(1<<30),
		)
	case rt.MemoryUsedBytes != nil:
		return fmt.Sprintf("%.1f GiB", float64(*rt.MemoryUsedBytes)/(1<<30))
	default:
		return "-"
	}
}

func writeAnnouncements(w io.Writer, announcements []api.Announcement) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tCREATED\tUNTIL\tTITLE")
	for _, a := range announcements {
		until := "-"
		if a.Until != nil {
			until = a.Until.Local().Format(time.DateTime)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a.Id, a.CreatedAt.Local().Format(time.DateTime), until, a.Title)
	}

	return tw.Flush()
}

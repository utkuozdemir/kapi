package policy_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestAnnouncements(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	path := filepath.Join(t.TempDir(), "state.yaml")
	eng, err := policy.New(settingsConfig(), path, clock)
	require.NoError(t, err)
	ids := func() []string {
		out := make([]string, 0, len(eng.Snapshot().Announcements))
		for _, a := range eng.Snapshot().Announcements {
			out = append(out, a.ID)
		}

		return out
	}

	first, err := eng.AddAnnouncement(policy.AnnouncementEdit{Title: " Model\noff ", Text: "a\r\nb\n"})
	require.NoError(t, err)
	require.Equal(t, "model_off", first)
	now = now.Add(time.Minute)
	second, err := eng.AddAnnouncement(policy.AnnouncementEdit{Title: "Model off", Until: new(now.Add(time.Hour))})
	require.NoError(t, err)
	require.Equal(t, "model_off_2", second)
	now = now.Add(time.Minute)
	third, err := eng.AddAnnouncement(policy.AnnouncementEdit{Title: "维护"})
	require.NoError(t, err)
	require.Equal(t, "announcement", third)
	require.Equal(t, []string{third, second, first}, ids())

	require.NoError(t, eng.UpdateAnnouncement(first, policy.AnnouncementEdit{Title: "Model on"}))
	err = eng.UpdateAnnouncement("none", policy.AnnouncementEdit{Title: "x"})
	require.ErrorIs(t, err, policy.ErrUnknownAnnouncement)

	eng, err = policy.New(settingsConfig(), path, clock)
	require.NoError(t, err)
	require.Equal(t, []string{third, second, first}, ids(), "the date and the order stay")
	oldest := eng.Snapshot().Announcements[2]
	require.Equal(t, "Model on", oldest.Title)
	require.Empty(t, oldest.Text)

	now = now.Add(time.Hour)
	err = eng.UpdateAnnouncement(second, policy.AnnouncementEdit{Title: "x"})
	require.ErrorIs(t, err, policy.ErrUnknownAnnouncement)
	require.Equal(t, []string{third, first}, ids(), "the second one has ended")

	require.NoError(t, eng.DeleteAnnouncement(third))
	require.ErrorIs(t, eng.DeleteAnnouncement(third), policy.ErrUnknownAnnouncement)
	require.Equal(t, []string{first}, ids())
}

func TestInvalidAnnouncements(t *testing.T) {
	t.Parallel()

	eng, err := policy.New(settingsConfig(), "", time.Now)
	require.NoError(t, err)
	for name, edit := range map[string]policy.AnnouncementEdit{
		"no title":   {Title: " \n", Text: "x"},
		"long title": {Title: strings.Repeat("é", 121)},
		"long text":  {Title: "x", Text: strings.Repeat("é", 5001)},
		"past end":   {Title: "x", Until: new(time.Now().Add(-time.Second))},
	} {
		_, err := eng.AddAnnouncement(edit)
		require.ErrorIs(t, err, policy.ErrInvalidSetting, name)
	}
	require.Empty(t, eng.Snapshot().Announcements)
}

func FuzzAnnouncements(f *testing.F) {
	f.Add("Maintenance", "**Saturday**\n- `mac`", int64(time.Hour))
	f.Add("\x00", "\r\n", int64(-1))
	f.Add("\xff: |", "\u2028#\t", int64(0))

	f.Fuzz(func(t *testing.T, title, text string, until int64) {
		path := filepath.Join(t.TempDir(), "state.yaml")
		eng, err := policy.New(settingsConfig(), path, time.Now)
		require.NoError(t, err)
		end := time.Now().Add(time.Duration(until))
		id, err := eng.AddAnnouncement(policy.AnnouncementEdit{Title: title, Text: text, Until: &end})
		if err != nil {
			return
		}
		require.True(t, config.IsValidID(id))

		// What was accepted must be the same after a restart.
		before := eng.Snapshot().Announcements
		eng, err = policy.New(settingsConfig(), path, time.Now)
		require.NoError(t, err)
		if after := eng.Snapshot().Announcements; len(after) > 0 {
			require.Equal(t, before[0].Title, after[0].Title)
			require.Equal(t, before[0].Text, after[0].Text)
		}
	})
}

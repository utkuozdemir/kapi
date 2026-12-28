package policy

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxAnnouncementTitle = 120  // characters
	maxAnnouncementText  = 5000 // characters
)

// ErrUnknownAnnouncement is returned when an announcement does not exist, or has ended.
var ErrUnknownAnnouncement = errors.New("unknown announcement")

// Announcement represents a message of the admins to all users.
type Announcement struct {
	Title     string     `yaml:"title"`
	Text      string     `yaml:"text,omitempty"` // Markdown
	CreatedAt time.Time  `yaml:"created_at"`
	Until     *time.Time `yaml:"until,omitempty"` // it has no end without it
}

func (a Announcement) hasEnded(now time.Time) bool {
	return a.Until != nil && !now.Before(*a.Until)
}

// AnnouncementSnapshot represents an announcement with its ID.
type AnnouncementSnapshot struct {
	Announcement

	ID string
}

// AnnouncementEdit contains everything which an admin writes in an announcement.
type AnnouncementEdit struct {
	Title string
	Text  string
	Until *time.Time
}

// AddAnnouncement adds an announcement and returns its ID, which is made from the title.
func (e *Engine) AddAnnouncement(edit AnnouncementEdit) (string, error) {
	var id string
	err := e.change(func(st *PersistedState) error {
		now := e.now().UTC()
		a, err := edit.applyTo(Announcement{CreatedAt: now}, now)
		if err != nil {
			return err
		}
		id, err = newID("", a.Title, "announcement", func(id string) bool { return hasKey(st.Announcements, id) })
		if err != nil {
			return err
		}
		st.Announcements[id] = a

		return nil
	})

	return id, err
}

// UpdateAnnouncement replaces the content of an announcement. Its ID and its date stay the same.
func (e *Engine) UpdateAnnouncement(id string, edit AnnouncementEdit) error {
	return e.change(func(st *PersistedState) error {
		now := e.now().UTC()
		a, ok := st.Announcements[id]
		if !ok || a.hasEnded(now) {
			return fmt.Errorf("%w %q", ErrUnknownAnnouncement, id)
		}
		a, err := edit.applyTo(a, now)
		if err != nil {
			return err
		}
		st.Announcements[id] = a

		return nil
	})
}

// DeleteAnnouncement removes an announcement.
func (e *Engine) DeleteAnnouncement(id string) error {
	return e.change(func(st *PersistedState) error {
		if !hasKey(st.Announcements, id) {
			return fmt.Errorf("%w %q", ErrUnknownAnnouncement, id)
		}
		delete(st.Announcements, id)

		return nil
	})
}

func (edit AnnouncementEdit) applyTo(a Announcement, now time.Time) (Announcement, error) {
	a.Title = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}

		return r
	}, edit.Title))
	a.Text = strings.TrimSpace(strings.ReplaceAll(edit.Text, "\r\n", "\n"))
	a.Until = nil
	if edit.Until != nil {
		a.Until = new(edit.Until.UTC())
	}

	switch {
	case a.Title == "":
		return a, fmt.Errorf("%w: an announcement needs a title", ErrInvalidSetting)
	case utf8.RuneCountInString(a.Title) > maxAnnouncementTitle:
		return a, fmt.Errorf("%w: the title can have at most %d characters", ErrInvalidSetting, maxAnnouncementTitle)
	case utf8.RuneCountInString(a.Text) > maxAnnouncementText:
		return a, fmt.Errorf("%w: the text can have at most %d characters", ErrInvalidSetting, maxAnnouncementText)
	case a.hasEnded(now):
		return a, fmt.Errorf("%w: the end must be in the future", ErrInvalidSetting)
	}

	return a, nil
}

// announcementsLocked returns the current announcements, the newest first.
func (e *Engine) announcementsLocked() []AnnouncementSnapshot {
	out := make([]AnnouncementSnapshot, 0, len(e.state.Announcements))
	for _, id := range slices.Sorted(maps.Keys(e.state.Announcements)) {
		out = append(out, AnnouncementSnapshot{Announcement: e.state.Announcements[id], ID: id})
	}
	slices.SortStableFunc(out, func(a, b AnnouncementSnapshot) int { return b.CreatedAt.Compare(a.CreatedAt) })

	return out
}

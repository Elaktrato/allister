package web

// The profile overview: per enabled plugin of the owner and per kind with
// at least one visible entry, the counts per status and up to
// profileCurrentMax covers of what the owner is currently on.

import (
	"context"

	"github.com/allister/allister/internal/library"
)

// profileCurrentMax is how many "currently on" covers a block shows.
const profileCurrentMax = 12

// profileOverview is the data of the overview page.
type profileOverview struct {
	Username, Base string
	// Own: the owner's preview (/u/ only); Accounts and Link say which of
	// the owner's switches are on, for its banner.
	Own, Public    bool
	Accounts, Link bool
	Blocks         []profileBlock
}

// profileBlock is one kind of one plugin.
type profileBlock struct {
	Icon, Label, ListURL string
	Total                int
	Counts               []tabView
	Current              []profileCover
}

// profileCover is one "currently on" entry: its title and cover only.
type profileCover struct {
	Title, Cover string
}

// buildProfileOverview reads the overview of sub: the owner's enabled
// plugins in registry order, their kinds in manifest order, each kind
// skipped while it has no visible entry.
func (s *server) buildProfileOverview(ctx context.Context, sub *profileSubject) (profileOverview, error) {
	v := profileOverview{Username: sub.owner.Username, Base: sub.base, Own: sub.own, Public: sub.public,
		Accounts: sub.owner.Accounts, Link: sub.owner.Link != ""}
	for _, m := range sub.plugins {
		lang := sub.titleLang(ctx, s, m)
		for _, k := range m.Kinds {
			q := sub.query(ctx, s, m, k)
			counts, err := sub.lib.Counts(ctx, q)
			if err != nil {
				return profileOverview{}, err
			}
			b := profileBlock{Label: k.LabelPlural, ListURL: sub.base + listURL(m, k.Key, "", "", 1)}
			b.Icon, _ = badge(m, k)
			for _, st := range listTabOrder {
				b.Total += counts[st]
				b.Counts = append(b.Counts, tabView{Label: statusLabel(k, st), Count: counts[st], Status: string(st),
					Href: sub.base + listURL(m, k.Key, string(st), "", 1)})
			}
			if b.Total == 0 {
				continue
			}
			active := library.Active
			q.Status = &active
			rows, err := sub.lib.Rows(ctx, q, lang, profileCurrentMax, 0) // the default order: newest activity first
			if err != nil {
				return profileOverview{}, err
			}
			for _, row := range rows {
				c := profileCover{Title: row.Title, Cover: sub.cover(row.Item.CoverPath)}
				if c.Title == "" {
					c.Title = "(untitled)"
				}
				b.Current = append(b.Current, c)
			}
			v.Blocks = append(v.Blocks, b)
		}
	}
	return v, nil
}

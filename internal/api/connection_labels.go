package api

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/momja/Jigsmith/internal/connectors"
)

func connectionCards(accounts []connectors.Connection) []connectionCard {
	cards := make([]connectionCard, len(accounts))
	for i, c := range accounts {
		cards[i].Connection = c
	}
	labelAccounts(cards)
	return cards
}

// Number duplicate names once across all personal accounts, before filtering
// suggestions or moving linked accounts to the top. Use creation order so a
// newly added account doesn't take a previous account's number.
func labelAccounts(cards []connectionCard) {
	reserved := make(map[string]bool)
	byName := make(map[string][]*connectionCard)
	for i := range cards {
		card := &cards[i]
		card.Label = card.Name
		key := strings.ToLower(card.Name)
		reserved[key] = true
		byName[key] = append(byName[key], card)
	}
	for _, group := range byName {
		if len(group) < 2 {
			continue
		}
		slices.SortFunc(group, func(a, b *connectionCard) int {
			if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
				return order
			}
			return strings.Compare(a.ID, b.ID)
		})
		n := 0
		for _, card := range group {
			for {
				n++
				card.Label = fmt.Sprintf("%s (%d)", card.Name, n)
				if !reserved[strings.ToLower(card.Label)] {
					break
				}
			}
		}
	}
}

func (v connectionPageView) accountLabel(c connectors.Connection) string {
	for _, card := range v.Connections {
		if card.ID == c.ID && card.Label != "" {
			return card.Label
		}
	}
	return c.Name
}

// The server limits saved names in bytes, including the numeric suffix.
func suggestedAccountName(app string, accounts []connectionCard) string {
	suffix := ""
	for n := 2; ; n++ {
		for len(app)+len(suffix) > 100 {
			_, size := utf8.DecodeLastRuneInString(app)
			app = app[:len(app)-size]
		}
		name := strings.TrimSpace(app) + suffix
		if !slices.ContainsFunc(accounts, func(c connectionCard) bool {
			return strings.EqualFold(c.Name, name)
		}) {
			return name
		}
		suffix = fmt.Sprintf(" %d", n)
	}
}

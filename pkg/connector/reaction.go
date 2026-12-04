// mautrix-gvoice - A Matrix-Google Voice puppeting bridge.
// Copyright (C) 2026 Tulir Asokan
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import "strings"

var gvReactionQuotePairs = []struct {
	open  string
	close string
}{
	{`"`, `"`},
	{"“", "”"},
	{"‘", "’"},
	{"'", "'"},
}

var gvReactionEmojis = []struct {
	text  string
	emoji string
}{
	{"Laughed at", "😂"},
	{"Emphasized", "‼️"},
	{"Questioned", "❓"},
	{"Disliked", "👎"},
	{"Loved", "❤️"},
	{"Liked", "👍"},
}

// normalizeGVReactionText converts the quoted SMS representation of iMessage
// Tapbacks into their emoji equivalents. Requiring a quoted message avoids
// changing ordinary messages that merely begin with a reaction verb.
func normalizeGVReactionText(text string) string {
	for _, reaction := range gvReactionEmojis {
		if !strings.HasPrefix(text, reaction.text) {
			continue
		}
		remainder := text[len(reaction.text):]
		if remainder == "" || (remainder[0] != ' ' && remainder[0] != '\t') {
			continue
		}
		remainder = strings.TrimLeft(remainder, " \t")
		for _, quotes := range gvReactionQuotePairs {
			if !strings.HasPrefix(remainder, quotes.open) {
				continue
			}
			trimmed := strings.TrimRight(remainder, " \t\r\n")
			if !strings.HasSuffix(trimmed, quotes.close) || len(trimmed) <= len(quotes.open)+len(quotes.close) {
				continue
			}
			return reaction.emoji + " " + remainder
		}
	}
	return text
}

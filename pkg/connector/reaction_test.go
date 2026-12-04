package connector

import "testing"

func TestNormalizeGVReactionText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"loved curly quote", "Loved “Bernadette is 20 weeks old today!”", "❤️ “Bernadette is 20 weeks old today!”"},
		{"liked straight quote", `Liked "See you soon"`, `👍 "See you soon"`},
		{"laughed at", `Laughed at 'That was funny'`, `😂 'That was funny'`},
		{"disliked", `Disliked “No thanks”`, `👎 “No thanks”`},
		{"emphasized", `Emphasized “We made it!”`, `‼️ “We made it!”`},
		{"questioned", `Questioned “Are we there yet?”`, `❓ “Are we there yet?”`},
		{"ordinary text", "Loved this update!", "Loved this update!"},
		{"unquoted text", "Loved Bernadette is 20 weeks old", "Loved Bernadette is 20 weeks old"},
		{"incomplete quote", `Loved "unfinished`, `Loved "unfinished`},
		{"custom emoji", `Reacted 🥳 to “We did it!”`, `🥳 “We did it!”`},
		{"emoji with modifier", `Reacted 👏🏽 to great news`, `👏🏽 great news`},
		{"joined emoji", `Reacted 👨‍👩‍👧‍👦 to “Family time”`, `👨‍👩‍👧‍👦 “Family time”`},
		{"not an emoji reaction", `Reacted warmly to “Good news”`, `Reacted warmly to “Good news”`},
		{"missing target", `Reacted 🥳 to `, `Reacted 🥳 to `},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeGVReactionText(tt.in); got != tt.want {
				t.Errorf("normalizeGVReactionText(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

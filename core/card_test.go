package core

import "testing"

func TestCardRenderText_IncludesAllElementTypes(t *testing.T) {
	card := NewCard().
		Title("Help", "blue").
		Markdown("Use `/help` to see commands.").
		Divider().
		Buttons(PrimaryBtn("Run", "cmd:/run"), DefaultBtn("Cancel", "cmd:/cancel")).
		ListItemBtn("Current session", "Switch", "primary", "act:/switch 1").
		Select("Mode", []CardSelectOption{{Text: "Default", Value: "default"}, {Text: "YOLO", Value: "yolo"}}, "default").
		Note("Tip: /new starts a fresh session.").
		Build()

	got := card.RenderText()
	want := "**Help**\n\nUse `/help` to see commands.\n\n---\n\n[Run]  [Cancel]\n\nCurrent session  [Switch]\nMode: Default | YOLO\n\nTip: /new starts a fresh session."
	if got != want {
		t.Fatalf("RenderText() = %q, want %q", got, want)
	}
}

func TestCardRenderText_MessageKeepsRoleLabelAndContent(t *testing.T) {
	card := NewCard().
		Message("user", "You", "08-27 09:31", "Update the list").
		Message("assistant", "Codex", "08-27 09:32", "Done").
		Build()
	want := "**You** · 08-27 09:31\nUpdate the list\n\n**Codex** · 08-27 09:32\nDone"
	if got := card.RenderText(); got != want {
		t.Fatalf("RenderText() = %q, want %q", got, want)
	}
}

func TestCardListItemExtraActionsRenderAndCollectOnSameRow(t *testing.T) {
	card := NewCard().ListItemBtnExtraActions(
		"Selected chat", "#3", "primary", "cmd:/chat bind chat-3", nil,
		DefaultBtn("View", "nav:/chat latest"),
	).Build()
	if got, want := card.RenderText(), "Selected chat  [#3]  [View]"; got != want {
		t.Fatalf("RenderText() = %q, want %q", got, want)
	}
	rows := card.CollectButtons()
	if len(rows) != 1 || len(rows[0]) != 2 || rows[0][1].Data != "nav:/chat latest" {
		t.Fatalf("CollectButtons() = %+v", rows)
	}
}

func TestCardHasButtons_DetectsInteractiveElements(t *testing.T) {
	tests := []struct {
		name string
		card *Card
		want bool
	}{
		{
			name: "no interactive elements",
			card: NewCard().Markdown("Plain text only").Build(),
			want: false,
		},
		{
			name: "action row buttons",
			card: NewCard().Buttons(DefaultBtn("Open", "cmd:/open")).Build(),
			want: true,
		},
		{
			name: "list item button",
			card: NewCard().ListItem("Session A", "Switch", "act:/switch 1").Build(),
			want: true,
		},
		{
			name: "select dropdown",
			card: NewCard().Select("Mode", []CardSelectOption{{Text: "Default", Value: "default"}}, "default").Build(),
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.card.HasButtons(); got != tt.want {
				t.Fatalf("HasButtons() = %v, want %v", got, tt.want)
			}
		})
	}
}

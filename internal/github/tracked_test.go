package github

import "testing"

func TestIssueReason(t *testing.T) {
	watch := []Label{{Repo: "zephyrproject-rtos/zephyr", Name: "area: Bluetooth"}}
	issue := func(author string, assignees []string, labels ...string) gqlIssue {
		var g gqlIssue
		g.ID = "I"
		g.Repository.NameWithOwner = "zephyrproject-rtos/zephyr"
		g.Author = &login{author}
		for _, a := range assignees {
			g.Assignees.Nodes = append(g.Assignees.Nodes, login{a})
		}
		for _, l := range labels {
			g.Labels.Nodes = append(g.Labels.Nodes, struct {
				Name string `json:"name"`
			}{l})
		}
		return g
	}
	cases := []struct {
		g      gqlIssue
		reason string
		label  string
	}{
		{issue("bob", []string{"me"}, "area: Bluetooth"), ReasonAssigned, "area: Bluetooth"},
		{issue("me", nil), ReasonOpened, ""},
		{issue("bob", nil, "Area: bluetooth"), "Area: bluetooth", "Area: bluetooth"},
		{issue("bob", []string{"carol"}, "bug"), ReasonInvolved, ""},
	}
	for i, c := range cases {
		is := c.g.toIssue("me", watch)
		if is.Reason != c.reason || is.Label != c.label {
			t.Errorf("%d: got reason %q label %q, want %q %q", i, is.Reason, is.Label, c.reason, c.label)
		}
	}
	other := issue("bob", nil, "area: Bluetooth")
	other.Repository.NameWithOwner = "o/r"
	if is := other.toIssue("me", watch); is.Reason != ReasonInvolved {
		t.Errorf("label from another repo matched: %q", is.Reason)
	}
}

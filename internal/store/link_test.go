package store

import "testing"

func TestParseLinkAndLinkHost(t *testing.T) {
	cases := []struct {
		link, host, repo string
		number           int64 // 0: no number
	}{
		// GitHub
		{"https://github.com/acme/shop/pull/481", "github.com", "acme/shop", 481},
		{"http://github.com/acme/shop/pull/481", "github.com", "acme/shop", 481},
		{"https://www.github.com/acme/shop/pull/481", "github.com", "acme/shop", 481},
		{"https://GitHub.com/Acme/Shop/pull/481", "github.com", "Acme/Shop", 481},
		{"github.com/acme/shop/pull/481", "github.com", "acme/shop", 481},
		{"  https://github.com/acme/shop/pull/481  ", "github.com", "acme/shop", 481},
		{"https://github.com/acme/shop/pull/481/", "github.com", "acme/shop", 481},
		{"https://github.com/acme/shop/pull/481/files", "github.com", "acme/shop", 481},
		{"https://github.com/acme/shop/pull/481?w=1", "github.com", "acme/shop", 481},
		{"https://github.com/acme/shop/pull/481#discussion_r1", "github.com", "acme/shop", 481},
		{"https://github.com/acme/shop/pull/481/files?w=1#diff-1", "github.com", "acme/shop", 481},
		{"https://github.com:443/acme/shop/pull/481", "github.com", "acme/shop", 481},
		{"https://github.com/acme/shop/issues/481", "github.com", "", 0},
		{"https://github.com/acme/shop/pull/abc", "github.com", "", 0},
		{"https://github.com/acme/shop/pull/-1", "github.com", "", 0},
		{"https://github.com/acme/shop/pulls", "github.com", "", 0},
		// GitLab, hosted, with subgroups, and self-hosted
		{"https://gitlab.com/acme/shop/-/merge_requests/12", "gitlab.com", "acme/shop", 12},
		{"https://gitlab.com/acme/web/shop/-/merge_requests/12/diffs", "gitlab.com", "acme/web/shop", 12},
		{"https://gitlab.com/acme/shop/-/merge_requests/12/?tab=diffs#note_1", "gitlab.com", "acme/shop", 12},
		{"http://git.example.com/team/app/-/merge_requests/7", "git.example.com", "team/app", 7},
		{"https://www.gitlab.com/acme/shop/-/merge_requests/12", "gitlab.com", "acme/shop", 12},
		{"https://gitlab.com/-/merge_requests/12", "gitlab.com", "", 0},
		{"https://gitlab.com/acme/shop/-/issues/12", "gitlab.com", "", 0},
		// Bitbucket
		{"https://bitbucket.org/acme/shop/pull-requests/9", "bitbucket.org", "acme/shop", 9},
		{"https://bitbucket.org/acme/shop/pull-requests/9/diff", "bitbucket.org", "acme/shop", 9},
		{"http://www.bitbucket.org/acme/shop/pull-requests/9?at=main", "bitbucket.org", "acme/shop", 9},
		{"https://bitbucket.org/acme/shop/pull-requests/x", "bitbucket.org", "", 0},
		// Anything else
		{"https://example.com/review/7", "example.com", "", 0},
		{"https://github.example.com/acme/shop/pull/481", "github.example.com", "", 0},
		{"http://[::1", "", "", 0},
		{"https://github.com/%zz", "", "", 0},
	}
	for _, c := range cases {
		if got := LinkHost(c.link); got != c.host {
			t.Errorf("LinkHost(%q) = %q, want %q", c.link, got, c.host)
		}
		repo, n := ParseLink(c.link)
		var num int64
		if n != nil {
			num = *n
		}
		if repo != c.repo || num != c.number || (n == nil) != (c.number == 0) {
			t.Errorf("ParseLink(%q) = %q, %v; want %q, %d", c.link, repo, n, c.repo, c.number)
		}
	}
}

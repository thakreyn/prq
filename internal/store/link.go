package store

import (
	"net/url"
	"strconv"
	"strings"
)

// ParseLink pulls the repo and PR number out of a GitHub, GitLab or
// Bitbucket link. For any other link it returns "" and nil.
//
//	github.com/{owner}/{repo}/pull/{n}
//	{host}/{group...}/{repo}/-/merge_requests/{n}   (any host, for self-hosted GitLab)
//	bitbucket.org/{workspace}/{repo}/pull-requests/{n}
func ParseLink(link string) (repo string, number *int64) {
	link = strings.TrimSpace(link)
	if !strings.Contains(link, "://") {
		link = "https://" + link
	}
	u, err := url.Parse(link)
	if err != nil {
		return "", nil
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	var segs []string
	for _, s := range strings.Split(u.Path, "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	num := func(s string) *int64 {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return nil
		}
		return &n
	}

	switch host {
	case "github.com":
		if len(segs) >= 4 && segs[2] == "pull" {
			if n := num(segs[3]); n != nil {
				return segs[0] + "/" + segs[1], n
			}
		}
	case "bitbucket.org":
		if len(segs) >= 4 && segs[2] == "pull-requests" {
			if n := num(segs[3]); n != nil {
				return segs[0] + "/" + segs[1], n
			}
		}
	}
	// GitLab, hosted or self-hosted: the "/-/merge_requests/" marker is unique to it.
	for i := 1; i+2 < len(segs); i++ {
		if segs[i] == "-" && segs[i+1] == "merge_requests" {
			if n := num(segs[i+2]); n != nil {
				return strings.Join(segs[:i], "/"), n
			}
		}
	}
	return "", nil
}

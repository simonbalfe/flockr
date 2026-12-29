package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

type PullRequestView struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Draft     bool   `json:"draft"`
	Author    string `json:"author"`
	Head      string `json:"head"`
	Base      string `json:"base"`
	Repo      string `json:"repo"`
	Owner     string `json:"owner"`
	RepoName  string `json:"repo_name"`
	UpdatedAt string `json:"updated_at"`
	HTMLURL   string `json:"html_url"`
	Comments  int    `json:"comments"`
}

func (s *Server) listRepoPullRequests(ctx context.Context, owner, repo string) ([]PullRequestView, error) {
	owner = strings.TrimSpace(owner)
	repo = strings.TrimSuffix(strings.TrimSpace(repo), ".git")
	if owner == "" || repo == "" {
		return []PullRequestView{}, nil
	}

	if target, err := s.resolveGitTarget(ctx, "", owner, repo, ""); err == nil {
		if target.Provider != "" && target.Provider != "github" {
			return []PullRequestView{}, nil
		}
	} else if gs := s.getGitStore(); gs != nil {
		if org, oerr := gs.GetGitOrg(ctx, owner); oerr == nil && org.Provider != "" && org.Provider != "github" {
			return []PullRequestView{}, nil
		}
	}

	q := url.Values{}
	q.Set("state", "open")
	q.Set("sort", "updated")
	q.Set("direction", "desc")
	q.Set("per_page", "50")
	apiPath := fmt.Sprintf("/repos/%s/%s/pulls?%s", url.PathEscape(owner), url.PathEscape(repo), q.Encode())
	raw, code, err := s.githubRequest(ctx, owner, http.MethodGet, apiPath, nil)
	if err != nil {
		return nil, err
	}
	if code == http.StatusNotFound {
		return []PullRequestView{}, nil
	}
	if code >= 300 {
		return nil, fmt.Errorf("github pulls returned %d: %s", code, strings.TrimSpace(string(raw)))
	}

	var prs []struct {
		Number    int    `json:"number"`
		Title     string `json:"title"`
		State     string `json:"state"`
		Draft     bool   `json:"draft"`
		UpdatedAt string `json:"updated_at"`
		HTMLURL   string `json:"html_url"`
		Comments  int    `json:"comments"`
		User      struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			Ref string `json:"ref"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := json.Unmarshal(raw, &prs); err != nil {
		return nil, err
	}
	out := make([]PullRequestView, 0, len(prs))
	fullRepo := owner + "/" + repo
	for _, pr := range prs {
		out = append(out, PullRequestView{
			Number:    pr.Number,
			Title:     pr.Title,
			State:     strings.ToLower(pr.State),
			Draft:     pr.Draft,
			Author:    pr.User.Login,
			Head:      pr.Head.Ref,
			Base:      pr.Base.Ref,
			Repo:      fullRepo,
			Owner:     owner,
			RepoName:  repo,
			UpdatedAt: pr.UpdatedAt,
			HTMLURL:   pr.HTMLURL,
			Comments:  pr.Comments,
		})
	}
	return out, nil
}

func (s *Server) listAllOpenPullRequests(ctx context.Context) ([]PullRequestView, error) {
	gs := s.getGitStore()
	if gs == nil {
		return []PullRequestView{}, nil
	}

	ownerSeen := make(map[string]bool)
	var owners []string
	addOwner := func(owner string) {
		o := strings.TrimSpace(owner)
		if o == "" {
			return
		}
		key := strings.ToLower(o)
		if ownerSeen[key] {
			return
		}
		ownerSeen[key] = true
		owners = append(owners, o)
	}

	if orgs, err := gs.ListGitOrgs(ctx); err == nil {
		for _, org := range orgs {
			if strings.EqualFold(org.Provider, "github") {
				addOwner(org.Owner)
			}
		}
	}
	if repos, err := gs.ListRepositories(ctx); err == nil {
		for _, repo := range repos {
			if strings.EqualFold(repo.Provider, "github") {
				addOwner(repo.Owner)
			}
		}
	}
	if len(owners) == 0 {
		return []PullRequestView{}, nil
	}

	type ownerGroup struct {
		tokenOwner string
		owners     []string
	}
	byToken := make(map[string]*ownerGroup)
	var tokenOrder []string
	for _, o := range owners {
		tok, err := s.resolveGitHubToken(ctx, o)
		if err != nil || tok == "" {
			continue
		}
		grp, ok := byToken[tok]
		if !ok {
			grp = &ownerGroup{tokenOwner: o}
			byToken[tok] = grp
			tokenOrder = append(tokenOrder, tok)
		}
		grp.owners = append(grp.owners, o)
	}
	if len(tokenOrder) == 0 {
		return nil, fmt.Errorf("no GitHub token configured for connected GitHub accounts")
	}

	seenURL := make(map[string]bool)
	out := make([]PullRequestView, 0)
	var firstErr error
	for _, tok := range tokenOrder {
		grp := byToken[tok]
		prs, err := s.searchOpenPullsForOwners(ctx, grp.tokenOwner, grp.owners)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, pr := range prs {
			key := pr.HTMLURL
			if key == "" {
				key = fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
			}
			if seenURL[key] {
				continue
			}
			seenURL[key] = true
			out = append(out, pr)
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out, nil
}

func (s *Server) searchOpenPullsForOwners(ctx context.Context, tokenOwner string, owners []string) ([]PullRequestView, error) {
	parts := []string{"is:pr", "is:open", "sort:updated-desc"}
	for _, o := range owners {
		parts = append(parts, "user:"+o)
	}
	queryStr := strings.Join(parts, " ")

	if prs, err := s.searchOpenPullsGraphQL(ctx, tokenOwner, queryStr); err == nil {
		return prs, nil
	}
	return s.searchOpenPullsREST(ctx, tokenOwner, queryStr)
}

func (s *Server) searchOpenPullsGraphQL(ctx context.Context, tokenOwner, queryStr string) ([]PullRequestView, error) {
	gql := map[string]any{
		"query": `query($q: String!) {
			search(query: $q, type: ISSUE, first: 50) {
				nodes {
					... on PullRequest {
						number
						title
						state
						isDraft
						url
						updatedAt
						headRefName
						baseRefName
						author { login }
						comments { totalCount }
						repository {
							nameWithOwner
							name
							owner { login }
						}
					}
				}
			}
		}`,
		"variables": map[string]any{
			"q": queryStr,
		},
	}
	raw, code, err := s.githubRequest(ctx, tokenOwner, http.MethodPost, "/graphql", gql)
	if err != nil {
		return nil, err
	}
	if code >= 300 {
		return nil, fmt.Errorf("github graphql returned %d: %s", code, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Data struct {
			Search struct {
				Nodes []struct {
					Number      int    `json:"number"`
					Title       string `json:"title"`
					State       string `json:"state"`
					IsDraft     bool   `json:"isDraft"`
					URL         string `json:"url"`
					UpdatedAt   string `json:"updatedAt"`
					HeadRefName string `json:"headRefName"`
					BaseRefName string `json:"baseRefName"`
					Author      *struct {
						Login string `json:"login"`
					} `json:"author"`
					Comments struct {
						TotalCount int `json:"totalCount"`
					} `json:"comments"`
					Repository struct {
						NameWithOwner string `json:"nameWithOwner"`
						Name          string `json:"name"`
						Owner         struct {
							Login string `json:"login"`
						} `json:"owner"`
					} `json:"repository"`
				} `json:"nodes"`
			} `json:"search"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	if len(parsed.Errors) > 0 && len(parsed.Data.Search.Nodes) == 0 {
		return nil, fmt.Errorf("github graphql error: %s", parsed.Errors[0].Message)
	}
	out := make([]PullRequestView, 0, len(parsed.Data.Search.Nodes))
	for _, n := range parsed.Data.Search.Nodes {
		if n.Number == 0 {
			continue
		}
		author := ""
		if n.Author != nil {
			author = n.Author.Login
		}
		owner := n.Repository.Owner.Login
		repoName := n.Repository.Name
		fullRepo := n.Repository.NameWithOwner
		if fullRepo == "" && owner != "" && repoName != "" {
			fullRepo = owner + "/" + repoName
		}
		out = append(out, PullRequestView{
			Number:    n.Number,
			Title:     n.Title,
			State:     strings.ToLower(n.State),
			Draft:     n.IsDraft,
			Author:    author,
			Head:      n.HeadRefName,
			Base:      n.BaseRefName,
			Repo:      fullRepo,
			Owner:     owner,
			RepoName:  repoName,
			UpdatedAt: n.UpdatedAt,
			HTMLURL:   n.URL,
			Comments:  n.Comments.TotalCount,
		})
	}
	return out, nil
}

func (s *Server) searchOpenPullsREST(ctx context.Context, tokenOwner, queryStr string) ([]PullRequestView, error) {
	q := url.Values{}
	q.Set("q", queryStr)
	q.Set("sort", "updated")
	q.Set("order", "desc")
	q.Set("per_page", "50")
	raw, code, err := s.githubRequest(ctx, tokenOwner, http.MethodGet, "/search/issues?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	if code >= 300 {
		return nil, fmt.Errorf("github search returned %d: %s", code, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Items []struct {
			Number        int    `json:"number"`
			Title         string `json:"title"`
			State         string `json:"state"`
			Draft         bool   `json:"draft"`
			UpdatedAt     string `json:"updated_at"`
			HTMLURL       string `json:"html_url"`
			Comments      int    `json:"comments"`
			RepositoryURL string `json:"repository_url"`
			User          struct {
				Login string `json:"login"`
			} `json:"user"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	out := make([]PullRequestView, 0, len(parsed.Items))
	for _, it := range parsed.Items {
		owner, repoName := parseGitHubRepoAPIURL(it.RepositoryURL)
		fullRepo := ""
		if owner != "" && repoName != "" {
			fullRepo = owner + "/" + repoName
		}
		out = append(out, PullRequestView{
			Number:    it.Number,
			Title:     it.Title,
			State:     strings.ToLower(it.State),
			Draft:     it.Draft,
			Author:    it.User.Login,
			Repo:      fullRepo,
			Owner:     owner,
			RepoName:  repoName,
			UpdatedAt: it.UpdatedAt,
			HTMLURL:   it.HTMLURL,
			Comments:  it.Comments,
		})
	}
	return out, nil
}

func parseGitHubRepoAPIURL(rawURL string) (string, string) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 3 && parts[len(parts)-3] == "repos" {
		return parts[len(parts)-2], parts[len(parts)-1]
	}
	if len(parts) >= 2 {
		return parts[len(parts)-2], parts[len(parts)-1]
	}
	return "", ""
}

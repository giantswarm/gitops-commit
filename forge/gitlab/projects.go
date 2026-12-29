package gitlab

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/giantswarm/gitops-commit/forge"
)

// Project is the GitLab metadata visible to the caller's credential.
type Project struct {
	ID                int64  `json:"id"`
	Path              string `json:"path"`
	PathWithNamespace string `json:"path_with_namespace"`
	DefaultBranch     string `json:"default_branch"`
	CloneURL          string `json:"http_url_to_repo"`
	// LastActivityAt is the project's activity timestamp. Use ReadCommit for a commit date.
	LastActivityAt time.Time          `json:"last_activity_at"`
	Topics         []string           `json:"topics"`
	Archived       bool               `json:"archived"`
	EmptyRepo      bool               `json:"empty_repo"`
	ForkedFrom     *ProjectReference  `json:"forked_from_project"`
	Statistics     *ProjectStatistics `json:"statistics"`
}

// ProjectReference identifies the source of a fork when the caller can see it.
type ProjectReference struct {
	ID                int64  `json:"id"`
	PathWithNamespace string `json:"path_with_namespace"`
}

// ProjectStatistics is present when GitLab includes repository statistics.
type ProjectStatistics struct {
	// RepositorySize is in bytes.
	RepositorySize int64 `json:"repository_size"`
}

// User identifies the current GitLab API user.
type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

// Group identifies a group visible to the caller.
type Group struct {
	ID       int64  `json:"id"`
	FullPath string `json:"full_path"`
}

// GroupOptions selects which groups to list. Zero values leave the filters unset.
type GroupOptions struct {
	TopLevelOnly   bool
	MinAccessLevel int
}

// GroupProjectOptions selects the projects to list for a group.
type GroupProjectOptions struct {
	IncludeSubgroups bool
	IncludeShared    bool
	Statistics       bool
}

// CurrentUser returns the GitLab user associated with the caller's client.
func (g *Reader) CurrentUser(ctx context.Context) (User, error) {
	var user User
	_, err := g.readJSON(ctx, "read current user", withEscapedPath(g.api, "user"), &user)
	return user, err
}

// ReadProject reads a project by numeric ID or full path. A 404 returns false.
func (g *Reader) ReadProject(ctx context.Context, project string, statistics bool) (Project, bool, error) {
	const operation = "read project"
	if !validPath(project) {
		return Project{}, false, fmt.Errorf("%s: %w: invalid project", operation, forge.ErrInvalidRequest)
	}
	endpoint := withEscapedPath(g.api, "projects", url.PathEscape(project))
	if statistics {
		endpoint.RawQuery = "statistics=true"
	}
	var result Project
	_, err := g.readJSON(ctx, operation, endpoint, &result)
	if isNotFound(err) {
		return Project{}, false, nil
	}
	return result, err == nil, err
}

// ProjectLanguages returns GitLab's language percentages for a project by ID or full path.
func (g *Reader) ProjectLanguages(ctx context.Context, project string) (map[string]float64, error) {
	const operation = "list project languages"
	if !validPath(project) {
		return nil, fmt.Errorf("%s: %w: invalid project", operation, forge.ErrInvalidRequest)
	}
	var languages map[string]float64
	_, err := g.readJSON(ctx, operation, withEscapedPath(g.api, "projects", url.PathEscape(project), "languages"), &languages)
	return languages, err
}

// ListGroups returns groups ordered by ID.
func (g *Reader) ListGroups(ctx context.Context, options GroupOptions) ([]Group, error) {
	const operation = "list groups"
	if options.MinAccessLevel < 0 {
		return nil, fmt.Errorf("%s: %w: negative minimum access level", operation, forge.ErrInvalidRequest)
	}
	query := url.Values{"order_by": {"id"}, "sort": {"asc"}}
	if options.TopLevelOnly {
		query.Set("top_level_only", "true")
	}
	if options.MinAccessLevel > 0 {
		query.Set("min_access_level", strconv.Itoa(options.MinAccessLevel))
	}
	groups, _, err := readPages[Group](ctx, g, operation, withEscapedPath(g.api, "groups"), query, false)
	return groups, err
}

// ListGroupProjects returns projects for a group ID or full path, ordered by ID.
// A 404 on the first page returns false.
func (g *Reader) ListGroupProjects(ctx context.Context, group string, options GroupProjectOptions) ([]Project, bool, error) {
	query := url.Values{
		"include_subgroups": {strconv.FormatBool(options.IncludeSubgroups)},
		"with_shared":       {strconv.FormatBool(options.IncludeShared)},
	}
	return g.listProjects(ctx, "list group projects", "groups", group, options.Statistics, query)
}

// ListUserProjects returns projects for a GitLab user ID or username, ordered by ID.
// A 404 on the first page returns false.
func (g *Reader) ListUserProjects(ctx context.Context, user string, statistics bool) ([]Project, bool, error) {
	if strings.Contains(user, "/") {
		return nil, false, fmt.Errorf("list user projects: %w: invalid user", forge.ErrInvalidRequest)
	}
	return g.listProjects(ctx, "list user projects", "users", user, statistics, url.Values{})
}

func (g *Reader) listProjects(ctx context.Context, operation, ownerKind, owner string, statistics bool, query url.Values) ([]Project, bool, error) {
	if !validPath(owner) {
		return nil, false, fmt.Errorf("%s: %w: invalid project owner", operation, forge.ErrInvalidRequest)
	}
	query.Set("order_by", "id")
	query.Set("sort", "asc")
	if statistics {
		query.Set("statistics", "true")
	}
	return readPages[Project](ctx, g, operation, withEscapedPath(g.api, ownerKind, url.PathEscape(owner), "projects"), query, true)
}

func isNotFound(err error) bool {
	var status *StatusError
	return errors.As(err, &status) && status.Status == http.StatusNotFound
}

func readPages[T any](ctx context.Context, g *Reader, operation string, endpoint *url.URL, query url.Values, allowMissing bool) ([]T, bool, error) {
	query.Set("per_page", "100")
	var result []T
	for page := 1; ; {
		items, headers, err := readPage[T](ctx, g, operation, endpoint, query, page)
		if allowMissing && page == 1 && isNotFound(err) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		result = append(result, items...)
		next, err := nextOffset(headers, page)
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", operation, err)
		}
		if next == 0 {
			return result, true, nil
		}
		if page == 1 && next == 2 {
			if last := lastOffset(headers); last >= next {
				result, err = readKnownPages(ctx, g, operation, endpoint, query, result, last)
				return result, err == nil, err
			}
		}
		page = next
	}
}

func readPage[T any](ctx context.Context, g *Reader, operation string, endpoint *url.URL, filters url.Values, page int) ([]T, http.Header, error) {
	query := maps.Clone(filters)
	query.Set("page", strconv.Itoa(page))
	target := *endpoint
	target.RawQuery = query.Encode()
	var items []T
	headers, err := g.readJSON(ctx, operation, &target, &items)
	return items, headers, err
}

func readKnownPages[T any](ctx context.Context, g *Reader, operation string, endpoint *url.URL, query url.Values, result []T, last int) ([]T, error) {
	const batchSize = 8
	for fetched := 1; fetched < last; {
		pages := make([][]T, min(batchSize, last-fetched))
		group, groupContext := errgroup.WithContext(ctx)
		for i := range pages {
			page := fetched + i + 1
			group.Go(func() error {
				items, _, err := readPage[T](groupContext, g, operation, endpoint, query, page)
				pages[i] = items
				return err
			})
		}
		if err := group.Wait(); err != nil {
			return nil, err
		}
		for _, items := range pages {
			result = append(result, items...)
		}
		fetched += len(pages)
	}
	return result, nil
}

var lastLink = regexp.MustCompile(`<([^>]+)>;[ \t]*rel="last"`)

func lastOffset(headers http.Header) int {
	for _, header := range headers.Values("Link") {
		if match := lastLink.FindStringSubmatch(header); match != nil {
			link, err := url.Parse(match[1])
			if err == nil {
				page, _ := strconv.Atoi(link.Query().Get("page"))
				return page
			}
		}
	}
	return 0
}

func nextOffset(headers http.Header, current int) (int, error) {
	for _, header := range headers.Values("Link") {
		if match := nextLink.FindStringSubmatch(header); match != nil {
			link, err := url.Parse(match[1])
			if err != nil {
				return 0, errors.New("invalid GitLab pagination link")
			}
			// Only the page number comes from the response. The endpoint and filters remain caller-controlled.
			return parseNextOffset(link.Query().Get("page"), current)
		}
	}
	if next := headers.Get("X-Next-Page"); next != "" {
		return parseNextOffset(next, current)
	}
	return 0, nil
}

func parseNextOffset(raw string, current int) (int, error) {
	page, err := strconv.Atoi(raw)
	if err != nil || page <= current {
		return 0, errors.New("invalid next GitLab page")
	}
	return page, nil
}

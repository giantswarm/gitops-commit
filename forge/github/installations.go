package github

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	gogithub "github.com/google/go-github/v94/github"
	"golang.org/x/sync/errgroup"

	"github.com/giantswarm/gitops-commit/forge"
)

// InstallationAccount identifies a GitHub App installation owner.
type InstallationAccount struct {
	Login string
	Type  string
}

// AuthenticatedUserLogin reads the login of the authenticated GitHub user.
func (g *Remote) AuthenticatedUserLogin(ctx context.Context) (string, error) {
	const op = "read authenticated GitHub user"
	user, _, err := g.gh.Users.Get(ctx, "")
	if err != nil {
		return "", wrap(op, err)
	}
	if user.GetLogin() == "" {
		return "", errors.New(op + ": response has no login")
	}
	return user.GetLogin(), nil
}

// ListUserInstallationAccounts lists the App installation owners visible to the
// person whose user access token the remote uses.
func (g *Remote) ListUserInstallationAccounts(ctx context.Context) ([]InstallationAccount, error) {
	const op = "list GitHub App installation accounts"
	installations, err := listPages(ctx, func(ctx context.Context, options gogithub.ListOptions) ([]*gogithub.Installation, *gogithub.Response, error) {
		return g.gh.Apps.ListUserInstallations(ctx, &options)
	})
	if err != nil {
		return nil, wrap(op, err)
	}
	result := make([]InstallationAccount, 0, len(installations))
	for _, installation := range installations {
		account := installation.GetAccount()
		if account.GetLogin() != "" {
			result = append(result, InstallationAccount{Login: account.GetLogin(), Type: account.GetType()})
		}
	}
	return result, nil
}

// FindInstallationID looks up an installation on an organization or user
// account using the GitHub App's JWT. An absent installation reports found=false.
func (g *Remote) FindInstallationID(ctx context.Context, owner string) (id int64, found bool, err error) {
	const op = "find GitHub App installation"
	owner = url.PathEscape(owner)
	installation, _, err := g.gh.Apps.GetOrganizationInstallation(ctx, owner)
	if hasStatus(err, http.StatusNotFound) {
		installation, _, err = g.gh.Apps.GetUserInstallation(ctx, owner)
	}
	switch {
	case hasStatus(err, http.StatusNotFound):
		return 0, false, nil
	case err != nil:
		return 0, false, wrap(op, err)
	case installation.GetID() <= 0:
		return 0, false, errors.New(op + ": response has no installation ID")
	default:
		return installation.GetID(), true, nil
	}
}

// CreateInstallationAccessToken mints an installation access token through a remote
// authenticated with the App's JWT.
func (g *Remote) CreateInstallationAccessToken(ctx context.Context, installationID int64) (token string, expiresAt time.Time, err error) {
	const op = "create GitHub App installation access token"
	record, _, err := g.gh.Apps.CreateInstallationToken(ctx, installationID, gogithub.CreateInstallationTokenRequest{})
	if err != nil {
		return "", time.Time{}, wrap(op, err)
	}
	if record.GetToken() == "" || record.GetExpiresAt().IsZero() {
		return "", time.Time{}, errors.New(op + ": response lacks token or expiry")
	}
	return record.GetToken(), record.GetExpiresAt().Time, nil
}

// ListInstallationRepositories lists the repositories visible to the remote's
// installation access token.
func (g *Remote) ListInstallationRepositories(ctx context.Context) ([]forge.RepositoryMetadata, error) {
	const op = "list GitHub App installation repositories"
	repositories, err := listPages(ctx, func(ctx context.Context, options gogithub.ListOptions) ([]*gogithub.Repository, *gogithub.Response, error) {
		result, response, err := g.gh.Apps.ListRepos(ctx, &options)
		if err != nil {
			return nil, response, err
		}
		if result == nil {
			return nil, response, errors.New("response has no repository list")
		}
		return result.Repositories, response, nil
	})
	if err != nil {
		return nil, wrap(op, err)
	}
	return metadataList(op, repositories)
}

// OwnerRepositories lists repositories on an organization or user account.
// The user listing is public-only, so callers checking access to named
// private repositories must check those repositories individually.
func (g *Remote) OwnerRepositories(ctx context.Context, owner string) (repositories []forge.RepositoryMetadata, userAccount bool, err error) {
	const op = "list GitHub owner repositories"
	owner = url.PathEscape(owner)
	results, err := listPages(ctx, func(ctx context.Context, options gogithub.ListOptions) ([]*gogithub.Repository, *gogithub.Response, error) {
		records, response, err := g.gh.Repositories.ListByOrg(ctx, owner, &gogithub.RepositoryListByOrgOptions{Type: "all", ListOptions: options})
		if options.Page > 1 && err != nil {
			return nil, response, errors.Join(errIncompleteListing, err)
		}
		return records, response, err
	})
	if !errors.Is(err, errIncompleteListing) && hasStatus(err, http.StatusNotFound) {
		userAccount = true
		results, err = listPages(ctx, func(ctx context.Context, options gogithub.ListOptions) ([]*gogithub.Repository, *gogithub.Response, error) {
			return g.gh.Repositories.ListByUser(ctx, owner, &gogithub.RepositoryListByUserOptions{Type: "all", ListOptions: options})
		})
	}
	if err != nil {
		return nil, userAccount, wrap(op, err)
	}
	repositories, err = metadataList(op, results)
	return repositories, userAccount, err
}

var errIncompleteListing = errors.New("owner repository listing ended early")

func metadataList(op string, repositories []*gogithub.Repository) ([]forge.RepositoryMetadata, error) {
	result := make([]forge.RepositoryMetadata, 0, len(repositories))
	for _, repository := range repositories {
		if repository == nil {
			return nil, errors.New(op + ": response contains a null repository")
		}
		result = append(result, repositoryMetadata(repository))
	}
	return result, nil
}

func listPages[T any](ctx context.Context, fetch func(context.Context, gogithub.ListOptions) ([]T, *gogithub.Response, error)) ([]T, error) {
	const perPage, concurrency = 100, 8
	first, response, err := fetch(ctx, gogithub.ListOptions{PerPage: perPage, Page: 1})
	if err != nil {
		return nil, err
	}
	if response.LastPage <= 1 {
		for current := 1; response.NextPage > current; {
			current = response.NextPage
			var page []T
			page, response, err = fetch(ctx, gogithub.ListOptions{PerPage: perPage, Page: current})
			if err != nil {
				return nil, err
			}
			first = append(first, page...)
		}
		return first, nil
	}

	lastPage := response.LastPage
	for fetched := 1; fetched < lastPage; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pages := make([][]T, min(concurrency, lastPage-fetched))
		group, pageContext := errgroup.WithContext(ctx)
		for index := range pages {
			pageNumber := fetched + index + 1
			group.Go(func() error {
				page, _, err := fetch(pageContext, gogithub.ListOptions{PerPage: perPage, Page: pageNumber})
				pages[index] = page
				return err
			})
		}
		if err := group.Wait(); err != nil {
			return nil, err
		}
		for _, page := range pages {
			first = append(first, page...)
		}
		fetched += len(pages)
	}
	return first, nil
}

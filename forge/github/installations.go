package github

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	gogithub "github.com/google/go-github/v93/github"
	"golang.org/x/sync/errgroup"

	"github.com/giantswarm/gitops-commit/forge"
)

// Account identifies a GitHub App installation owner.
type Account struct {
	Login string
	Type  string
}

// AuthenticatedLogin reads the login of the person whose token the remote uses.
func (g *Remote) AuthenticatedLogin(ctx context.Context) (string, error) {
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

// UserInstallationAccounts lists the App installation owners visible to the
// person whose user access token the remote uses.
func (g *Remote) UserInstallationAccounts(ctx context.Context) ([]Account, error) {
	const op = "list GitHub App installation accounts"
	installations, err := listPages(ctx, func(ctx context.Context, options gogithub.ListOptions) ([]*gogithub.Installation, *gogithub.Response, error) {
		return g.gh.Apps.ListUserInstallations(ctx, &options)
	})
	if err != nil {
		return nil, wrap(op, err)
	}
	result := make([]Account, 0, len(installations))
	for _, installation := range installations {
		account := installation.GetAccount()
		if account.GetLogin() != "" {
			result = append(result, Account{Login: account.GetLogin(), Type: account.GetType()})
		}
	}
	return result, nil
}

// FindInstallation finds the authenticated App's installation on an
// organization or user account. An absent installation reports found=false.
func (g *Remote) FindInstallation(ctx context.Context, owner string) (id int64, found bool, err error) {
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

// InstallationToken mints an installation access token through a remote
// authenticated with the App's JWT.
func (g *Remote) InstallationToken(ctx context.Context, id int64) (token string, expiry time.Time, err error) {
	const op = "mint GitHub App installation token"
	record, _, err := g.gh.Apps.CreateInstallationToken(ctx, id, nil)
	if err != nil {
		return "", time.Time{}, wrap(op, err)
	}
	if record.GetToken() == "" || record.GetExpiresAt().IsZero() {
		return "", time.Time{}, errors.New(op + ": response lacks token or expiry")
	}
	return record.GetToken(), record.GetExpiresAt().Time, nil
}

// InstallationRepositories lists the repositories visible to the remote's
// installation access token.
func (g *Remote) InstallationRepositories(ctx context.Context) ([]forge.RepositoryMetadata, error) {
	const op = "list GitHub App installation repositories"
	repositories, err := listPages(ctx, func(ctx context.Context, options gogithub.ListOptions) ([]*gogithub.Repository, *gogithub.Response, error) {
		result, response, err := g.gh.Apps.ListRepos(ctx, &options)
		if err != nil {
			return nil, response, err
		}
		return result.Repositories, response, nil
	})
	if err != nil {
		return nil, wrap(op, err)
	}
	return metadataList(repositories), nil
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
	return metadataList(results), userAccount, nil
}

var errIncompleteListing = errors.New("owner repository listing ended early")

func metadataList(repositories []*gogithub.Repository) []forge.RepositoryMetadata {
	result := make([]forge.RepositoryMetadata, 0, len(repositories))
	for _, repository := range repositories {
		result = append(result, repositoryMetadata(repository))
	}
	return result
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

	pages := make([][]T, response.LastPage)
	pages[0] = first
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(concurrency)
	for i := 1; i < len(pages); i++ {
		group.Go(func() error {
			page, _, err := fetch(ctx, gogithub.ListOptions{PerPage: perPage, Page: i + 1})
			pages[i] = page
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return slices.Concat(pages...), nil
}

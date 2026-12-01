package forge

import "fmt"

type Kind string

const (
	KindRepoOpen Kind = "repo-open"
	KindChange   Kind = "change"
	KindByBranch Kind = "change-by-branch"
	KindQuery    Kind = "query"

	KindRefChecks Kind = "ref-checks"
	KindRuns      Kind = "runs"
	KindRun       Kind = "run"
	KindJob       Kind = "job"
)

// Key identifies a cached resource. It is comparable and usable as a map key.
// For KindQuery, Repo.Forge carries the forge name.
type Key struct {
	Kind   Kind    `json:"kind"`
	Repo   RepoRef `json:"repo"`
	Number int     `json:"number"`
	Branch string  `json:"branch"`
	Query  string  `json:"query"`
	Limit  int     `json:"limit"`
	Ref    string  `json:"ref,omitempty"`
	ID     int64   `json:"id,omitempty"`
}

func RepoOpen(r RepoRef) Key { return Key{Kind: KindRepoOpen, Repo: r} }

func ChangeKey(r RepoRef, n int) Key { return Key{Kind: KindChange, Repo: r, Number: n} }

func ByBranch(r RepoRef, branch string) Key {
	return Key{Kind: KindByBranch, Repo: r, Branch: branch}
}

func Query(forge, q string, limit int) Key {
	return Key{Kind: KindQuery, Repo: RepoRef{Forge: forge}, Query: q, Limit: limit}
}

func RefChecksKey(r RepoRef, ref string) Key {
	return Key{Kind: KindRefChecks, Repo: r, Ref: ref}
}

func RunsKey(r RepoRef, branch string) Key {
	return Key{Kind: KindRuns, Repo: r, Branch: branch}
}

func RunKey(r RepoRef, id int64) Key { return Key{Kind: KindRun, Repo: r, ID: id} }

func JobKey(r RepoRef, id int64) Key { return Key{Kind: KindJob, Repo: r, ID: id} }

func (k Key) IsList() bool { return k.Kind != KindChange }

func (k Key) IsActions() bool {
	switch k.Kind {
	case KindRefChecks, KindRuns, KindRun, KindJob:
		return true
	default:
		return false
	}
}

func (k Key) String() string {
	switch k.Kind {
	case KindChange:
		return fmt.Sprintf("%s:%s#%d", k.Kind, k.Repo, k.Number)
	case KindByBranch:
		return fmt.Sprintf("%s:%s@%s", k.Kind, k.Repo, k.Branch)
	case KindQuery:
		return fmt.Sprintf("%s:%s:%s#%d", k.Kind, k.Repo.Forge, k.Query, k.Limit)
	case KindRefChecks:
		return fmt.Sprintf("%s:%s@%s", k.Kind, k.Repo, k.Ref)
	case KindRuns:
		return fmt.Sprintf("%s:%s@%s", k.Kind, k.Repo, k.Branch)
	case KindRun, KindJob:
		return fmt.Sprintf("%s:%s#%d", k.Kind, k.Repo, k.ID)
	default:
		return fmt.Sprintf("%s:%s", k.Kind, k.Repo)
	}
}

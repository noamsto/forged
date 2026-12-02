package github

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"testing"

	"github.com/noamsto/forged/forge"
)

var connectionSize = regexp.MustCompile(`\b(?:first|last):\s*([^,)\s]*)`)

// graphQLCost is GitHub's documented primary cost: every connection adds the
// product of its enclosing connections' sizes, and the total is divided by
// 100, rounded, with a minimum of 1.
func graphQLCost(t *testing.T, query string) int {
	t.Helper()
	requests := 0
	sizes := []int{}
	product := func() int {
		p := 1
		for _, s := range sizes {
			p *= s
		}
		return p
	}
	pending := 0
	args := -1
	for i := 0; i < len(query); i++ {
		c := query[i]
		if args >= 0 {
			// Braces inside parentheses are object literals, not selections.
			if c != ')' {
				continue
			}
			pending = 0
			if m := connectionSize.FindStringSubmatch(query[args:i]); m != nil {
				n, err := strconv.Atoi(m[1])
				if err != nil {
					t.Fatalf("connection size %q is not an integer literal", m[1])
				}
				pending = n
			}
			args = -1
			continue
		}
		switch c {
		case '(':
			args = i + 1
		case '{':
			if pending > 0 {
				requests += product()
				sizes = append(sizes, pending)
			} else {
				sizes = append(sizes, 1)
			}
			pending = 0
		case '}':
			if len(sizes) == 0 {
				t.Fatalf("unbalanced } at offset %d", i)
			}
			sizes = sizes[:len(sizes)-1]
		case ' ', '\t', '\n', ')':
		default:
			pending = 0
		}
	}
	return max(1, int(math.Round(float64(requests)/100)))
}

func TestGraphQLCostMatchesGitHub(t *testing.T) {
	byBranch := func(n int) string {
		return fmt.Sprintf(`query{repository(owner:"o",name:"n"){pullRequests(first:%d){nodes{`, n) + lightFields + `}}}}`
	}
	getMany := func(fields string, count int) string {
		nums := make([]int, count)
		for i := range nums {
			nums[i] = i + 1
		}
		q, _ := buildBatchQuery([]repoGroup{{Repo: forge.RepoRef{Owner: "o", Name: "n"}, Numbers: nums}}, fields)
		return q
	}
	tests := []struct {
		name  string
		query string
		want  int
	}{
		{"by-branch first:100", byBranch(100), 4},
		{"by-branch first:50", byBranch(50), 2},
		{"GetMany 20 refs changeFields", getMany(changeFields, 20), 1},
		{"GetMany 50 refs lightFields", getMany(lightFields, 50), 2},
		{"GetMany 1 ref lightFields", getMany(lightFields, 1), 1},
		// A commits chunk is the expensive one: each of its 5 selections carries
		// commits(100) x authors(100) = 101 points, so 505 points round to 5.
		{"Commits 5 refs commitsFields", getMany(commitsFields, 5), 5},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := graphQLCost(t, tc.query); got != tc.want {
				t.Errorf("cost = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestListPagesCostOnePoint(t *testing.T) {
	for name, q := range map[string]string{"byBranchQuery": byBranchQuery, "listQuery": listQuery} {
		if got := graphQLCost(t, q); got != 1 {
			t.Errorf("%s cost = %d, want 1", name, got)
		}
	}
}

func TestRefChecksCostsOnePoint(t *testing.T) {
	if got := graphQLCost(t, refChecksQuery); got != 1 {
		t.Errorf("refChecksQuery cost = %d, want 1", got)
	}
}

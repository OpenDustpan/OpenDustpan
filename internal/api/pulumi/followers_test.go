package pulumi_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dependency"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
)

var errFollowerRead = errors.New("follower read failed")

// followerReads is a graph and an authorizer in memory. Each port returns its
// data also together with its error, so a caller that ignores the error would
// disclose names.
type followerReads struct {
	source    graph.Unit
	followers []graph.Unit
	edges     []graph.Edge
	facts     map[graph.Unit]graph.Facts
	readable  map[graph.Unit]bool

	edgesErr, factsErr, readableErr error
	// allowSource is how many reads of the source the authorizer allows.
	allowSource int
	denied      string
	count       int64
	noPort      string

	described []graph.Unit
	graphs    int
	checked   int
}

// newFollowerReads returns four live readable followers of the stack web/prod.
func newFollowerReads() *followerReads {
	s := &followerReads{
		source:    graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "stk-test"},
		followers: nil, edges: nil, facts: map[graph.Unit]graph.Facts{}, readable: map[graph.Unit]bool{},
		edgesErr: nil, factsErr: nil, readableErr: nil, allowSource: 2, denied: "", count: 4, noPort: "",
		described: nil, graphs: 0, checked: 0,
	}
	for _, name := range []string{"one", "two", "three", "four"} {
		s.followers = append(s.followers, graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "stk-" + name})
	}
	s.link()

	return s
}

func (s *followerReads) Edges(
	_ context.Context, _ []graph.Unit, _ graph.Direction, _ time.Time, _ int,
) ([]graph.Edge, error) {
	return s.edges, s.edgesErr
}

func (s *followerReads) Describe(_ context.Context, units []graph.Unit) (map[graph.Unit]graph.Facts, error) {
	if !slices.Contains(units, s.source) {
		s.described = append(s.described, units...)
		return maps.Clone(s.facts), s.factsErr
	}

	return maps.Clone(s.facts), nil
}

func (s *followerReads) Readable(_ context.Context, units []graph.Unit) (map[graph.Unit]bool, error) {
	if !slices.Contains(units, s.source) {
		return maps.Clone(s.readable), s.readableErr
	}

	return maps.Clone(s.readable), nil
}

func (s *followerReads) Authorize(
	_ context.Context, p identity.Principal, a identity.Action, obj identity.Object,
) error {
	if a != identity.ActionUnitRead {
		return nil
	}
	if p.Subject != "tester" || p.Admin || obj.UnitID() == s.denied {
		return identity.ErrDenied
	}
	if obj.UnitID() == s.source.ID {
		s.checked++
		if s.checked > s.allowSource {
			return identity.ErrDenied
		}
	}

	return nil
}

func (s *followerReads) ListObjects(
	context.Context, identity.Principal, identity.Action,
) (identity.Scope, error) {
	return identity.Every(), nil
}

// link derives the declarations, the facts and the read scope from the source
// and the followers.
func (s *followerReads) link() {
	clear(s.facts)
	clear(s.readable)
	s.edges = nil
	s.readable[s.source] = true
	s.facts[s.source] = graph.Facts{Name: "web/prod", Collection: "", Owners: nil, Deleted: false}
	for _, u := range s.followers {
		s.readable[u] = true
		name := "web/" + strings.TrimPrefix(u.ID, "stk-")
		s.facts[u] = graph.Facts{Name: name, Collection: "", Owners: nil, Deleted: false}
		s.edges = append(s.edges, graph.Edge{
			LastSeen: time.Unix(1, 0), Source: s.source, Dependent: u,
			Kind: "follows", Evidence: "declared", Ambiguous: false,
		})
	}
}

func (s *followerReads) remove(u graph.Unit) {
	f := s.facts[u]
	f.Deleted = true
	s.facts[u] = f
}

// sources is the factory of the handler. It gives no port to another caller.
func (s *followerReads) sources(p identity.Principal) graph.Sources {
	s.graphs++
	src := graph.Sources{Edges: s, Units: s, Access: s, Now: nil}
	if p.Subject != "tester" || p.Admin {
		return graph.Sources{Edges: nil, Units: nil, Access: nil, Now: nil}
	}
	switch s.noPort {
	case "edges":
		src.Edges = nil
	case "units":
		src.Units = nil
	case "access":
		src.Access = nil
	default:
	}

	return src
}

// refuse sends the delete to a store that refuses it for the followers, and
// returns the answer.
func (s *followerReads) refuse(t *testing.T, target string) string {
	t.Helper()
	declared := make([]graph.Edge, 0, len(s.followers))
	for _, u := range s.followers {
		var e graph.Edge
		e.Source, e.Dependent = s.source, u
		declared = append(declared, e)
	}
	blocked := dependency.NewDependentsError(s.source, int64(len(s.followers)), func() ([]graph.Edge, error) {
		return declared, nil
	})
	if len(blocked.Followers()) != len(s.followers) {
		t.Fatal("the refusal carries no followers")
	}
	blocked.Count = s.count

	handler, _, _ := buildDeleteHandler(t, deleteFixtureOptions{
		deleteErr: blocked, audit: nil, state: nil, logs: io.Discard, authz: s, sources: s.sources,
	})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, deleteRequest(t, target))
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete answers %d, want 409", rec.Code)
	}

	return strings.TrimSpace(rec.Body.String())
}

// countMessage is the message of a refusal that names no follower.
func (s *followerReads) countMessage() string {
	return fmt.Sprintf(
		"Dependent stacks and workspaces: %d. To delete this stack, use pulumi stack rm --force.",
		s.count,
	)
}

const removeWebProd = "/api/stacks/acme/web/prod"

// TestFollowerNames checks which names a refused stack delete gives.
func TestFollowerNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*followerReads)
		want   string
	}{
		{"the first three", func(*followerReads) {}, "web/one, web/two, web/three"},
		{"a deleted follower is not named", func(s *followerReads) {
			s.remove(s.followers[0])
		}, "web/two, web/three, web/four"},
		{"a hidden follower is not named", func(s *followerReads) {
			delete(s.readable, s.followers[1])
		}, "web/one, web/three, web/four"},
		{"one live readable follower", func(s *followerReads) {
			s.remove(s.followers[0])
			s.remove(s.followers[1])
			delete(s.readable, s.followers[2])
		}, "web/four"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newFollowerReads()
			tc.change(s)
			got, count := s.refuse(t, removeWebProd), s.countMessage()
			want := `{"message":"` + count + ` Readable dependents: ` + tc.want + `.","code":409,"errorCode":"trigger.dependents"}`
			if got != want {
				t.Errorf("got %s, want %s", got, want)
			}
			for _, u := range s.described {
				if !s.readable[u] {
					t.Error("the handler read the facts of a hidden follower")
				}
			}
		})
	}
}

// TestFollowerNamesHidden checks each guard of the names alone: every other
// condition is valid, and the answer must hold only the count.
func TestFollowerNamesHidden(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*followerReads)
	}{
		{"count differs from the followers", func(s *followerReads) { s.count = 5 }},
		{"source in another namespace", func(s *followerReads) {
			s.source.Namespace = "other"
			for i := range s.followers {
				s.followers[i].Namespace = "other"
			}
			s.link()
		}},
		{"source of another tool", func(s *followerReads) { s.source.Tool = "opentofu"; s.link() }},
		{"source replaced", func(s *followerReads) { s.source.ID = "stk-old"; s.link() }},
		{"source denied", func(s *followerReads) { s.allowSource = 0 }},
		{"source denied at the end", func(s *followerReads) { s.allowSource = 1 }},
		{"source out of scope", func(s *followerReads) { delete(s.readable, s.source) }},
		{"source deleted", func(s *followerReads) { s.remove(s.source) }},
		{"source renamed", func(s *followerReads) {
			s.facts[s.source] = graph.Facts{Name: "web/new", Collection: "", Owners: nil, Deleted: false}
		}},
		{"no edge port", func(s *followerReads) { s.noPort = "edges" }},
		{"no unit port", func(s *followerReads) { s.noPort = "units" }},
		{"no access port", func(s *followerReads) { s.noPort = "access" }},
		{"declarations fail", func(s *followerReads) { s.edgesErr = errFollowerRead }},
		{"a declaration is gone", func(s *followerReads) { s.edges = s.edges[:3] }},
		{"a declaration is new", func(s *followerReads) { s.edges[3].Dependent.ID = "stk-new" }},
		{"a declaration twice", func(s *followerReads) { s.edges[3] = s.edges[0] }},
		{"declaration of another source", func(s *followerReads) { s.edges[3].Source.ID = "stk-other" }},
		{"declaration of an unknown tool", func(s *followerReads) {
			s.followers[3].Tool = "unknown"
			s.link()
		}},
		{"declaration of another kind", func(s *followerReads) { s.edges[3].Kind = "output-read" }},
		{"declaration with other evidence", func(s *followerReads) { s.edges[3].Evidence = "job" }},
		{"ambiguous declaration", func(s *followerReads) { s.edges[3].Ambiguous = true }},
		{"declaration with no time", func(s *followerReads) { s.edges[3].LastSeen = time.Time{} }},
		{"scope fails", func(s *followerReads) { s.readableErr = errFollowerRead }},
		{"facts fail", func(s *followerReads) { s.factsErr = errFollowerRead }},
		{"a follower has no facts", func(s *followerReads) { delete(s.facts, s.followers[1]) }},
		{"a follower is denied", func(s *followerReads) { s.denied = s.followers[1].ID }},
		{"a follower has an invalid name", func(s *followerReads) {
			s.facts[s.followers[1]] = graph.Facts{Name: "web/\x1b[31m\r\n", Collection: "", Owners: nil, Deleted: false}
		}},
		{"all followers are hidden", func(s *followerReads) {
			for _, u := range s.followers {
				delete(s.readable, u)
			}
		}},
		{"all followers are deleted", func(s *followerReads) {
			for _, u := range s.followers {
				s.remove(u)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newFollowerReads()
			tc.change(s)
			got, count := s.refuse(t, removeWebProd), s.countMessage()
			if want := `{"message":"` + count + `","code":409,"errorCode":"trigger.dependents"}`; got != want {
				t.Errorf("got %s, want %s", got, want)
			}
			if s.allowSource == 0 && s.graphs != 0 {
				t.Error("the handler read the graph for a source that the caller cannot read")
			}
		})
	}
}

// TestFollowerNamesForced checks that a forced delete reads no follower.
func TestFollowerNamesForced(t *testing.T) {
	t.Parallel()
	s := newFollowerReads()
	got := s.refuse(t, removeWebProd+"?force=true")
	if strings.Contains(got, "web/") || s.graphs != 0 {
		t.Errorf("a forced delete read the graph %d times and answered %s", s.graphs, got)
	}
}

// Package agents is the agent-to-agent layer: specialist agents (the cloud
// agent, the QE agent, and any a customer adds) publish skills in a
// Registry, and any agent can call another's skill by name or hand a task
// off to it. Calls carry a trace, a depth limit and the caller's identity,
// so a chain of agents can never loop forever or act as someone else.
//
// The package also holds the retrieval index (RAG) the agents share for
// engagement documents.
//
// Skills are read-only by contract: they analyse, extract, estimate and
// draft. Nothing reachable through a skill changes infrastructure, approves
// a release or sends a message; those stay with people and the signed
// release pipeline.
package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Skill is one capability an agent offers to people and other agents.
type Skill struct {
	Name        string `json:"name"` // "<agent>.<skill>", e.g. cloud.scan
	Agent       string `json:"agent"`
	Description string `json:"description"`
	// Input and Output describe the JSON shapes (free-form JSON Schema-like hints).
	Input  map[string]string                                 `json:"input,omitempty"`
	Output string                                            `json:"output,omitempty"`
	Run    func(ctx context.Context, call Call) (any, error) `json:"-"`
}

// Card describes an agent and its skills (an "agent card").
type Card struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Edition     string  `json:"edition"` // community | enterprise
	Skills      []Skill `json:"skills"`
}

// Call is one skill invocation.
type Call struct {
	Skill  string          `json:"skill"`
	Input  json.RawMessage `json:"input"`
	Scope  string          `json:"scope,omitempty"` // engagement id
	Actor  string          `json:"actor"`           // the person the chain acts for
	From   string          `json:"from,omitempty"`  // calling agent ("" = a person)
	Trace  []Hop           `json:"trace,omitempty"`
	Reason string          `json:"reason,omitempty"` // why a hand-off happened
	reg    *Registry
}

// Hop is one step in a chain of agent calls.
type Hop struct {
	From  string        `json:"from"`
	Skill string        `json:"skill"`
	At    time.Time     `json:"at"`
	Took  time.Duration `json:"took"`
	Err   string        `json:"error,omitempty"`
}

// Result is a skill's answer with the chain that produced it.
type Result struct {
	Skill  string          `json:"skill"`
	Output json.RawMessage `json:"output"`
	Trace  []Hop           `json:"trace"`
}

// Errors.
var (
	ErrNoSkill = errors.New("agents: no such skill")
	ErrDepth   = errors.New("agents: too many hand-offs")
	ErrLoop    = errors.New("agents: a skill called itself through other agents")
	ErrInput   = errors.New("agents: invalid input")
)

// MaxDepth limits how many agents a chain may pass through.
const MaxDepth = 6

// Registry holds agents and their skills.
type Registry struct {
	mu     sync.RWMutex
	cards  map[string]Card
	skills map[string]Skill
	now    func() time.Time
	// Observe, when set, sees every finished hop (for audit logs and metrics).
	Observe func(Call, Hop)
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{cards: map[string]Card{}, skills: map[string]Skill{}, now: time.Now}
}

// Register adds an agent. Skill names must be unique across agents.
func (r *Registry) Register(c Card) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c.Name == "" {
		return fmt.Errorf("%w: agent needs a name", ErrInput)
	}
	for _, s := range c.Skills {
		if !strings.HasPrefix(s.Name, c.Name+".") {
			return fmt.Errorf("%w: skill %q must start with %q", ErrInput, s.Name, c.Name+".")
		}
		if _, dup := r.skills[s.Name]; dup {
			return fmt.Errorf("%w: skill %q is already registered", ErrInput, s.Name)
		}
		if s.Run == nil {
			return fmt.Errorf("%w: skill %q has no Run", ErrInput, s.Name)
		}
	}
	for i := range c.Skills {
		c.Skills[i].Agent = c.Name
		r.skills[c.Skills[i].Name] = c.Skills[i]
	}
	r.cards[c.Name] = c
	return nil
}

// Cards lists agents, sorted by name.
func (r *Registry) Cards() []Card {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Card, 0, len(r.cards))
	for _, c := range r.cards {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Invoke runs a skill for a person (the start of a chain).
func (r *Registry) Invoke(ctx context.Context, skill, scope, actor string, input any) (Result, error) {
	raw, err := toRaw(input)
	if err != nil {
		return Result{}, err
	}
	return r.run(ctx, Call{Skill: skill, Input: raw, Scope: scope, Actor: actor})
}

func toRaw(v any) (json.RawMessage, error) {
	switch x := v.(type) {
	case json.RawMessage:
		return x, nil
	case []byte:
		return x, nil
	case nil:
		return json.RawMessage("{}"), nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInput, err)
	}
	return b, nil
}

// Handoff calls another agent's skill from inside a skill. The new call
// keeps the scope and the person it acts for, and extends the trace.
func (c Call) Handoff(ctx context.Context, skill, reason string, input any) (json.RawMessage, error) {
	if c.reg == nil {
		return nil, fmt.Errorf("%w: hand-off outside a registry call", ErrInput)
	}
	raw, err := toRaw(input)
	if err != nil {
		return nil, err
	}
	from := c.Skill
	if i := strings.Index(from, "."); i > 0 {
		from = from[:i]
	}
	res, err := c.reg.run(ctx, Call{Skill: skill, Input: raw, Scope: c.Scope, Actor: c.Actor, From: from, Trace: c.Trace, Reason: reason})
	return res.Output, err
}

// Decode unmarshals the call's input.
func (c Call) Decode(v any) error {
	if len(c.Input) == 0 {
		return nil
	}
	if err := json.Unmarshal(c.Input, v); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrInput, c.Skill, err)
	}
	return nil
}

func (r *Registry) run(ctx context.Context, c Call) (Result, error) {
	r.mu.RLock()
	s, ok := r.skills[c.Skill]
	r.mu.RUnlock()
	if !ok {
		return Result{}, fmt.Errorf("%w: %s", ErrNoSkill, c.Skill)
	}
	if len(c.Trace) >= MaxDepth {
		return Result{Trace: c.Trace}, ErrDepth
	}
	for _, h := range c.Trace {
		if h.Skill == c.Skill {
			return Result{Trace: c.Trace}, fmt.Errorf("%w: %s", ErrLoop, c.Skill)
		}
	}
	c.reg = r
	start := r.now()
	from := c.From
	if from == "" {
		from = "person:" + c.Actor
	}
	hop := Hop{From: from, Skill: c.Skill, At: start}
	c.Trace = append(append([]Hop(nil), c.Trace...), hop)
	out, err := s.Run(ctx, c)
	hop.Took = r.now().Sub(start)
	if err != nil {
		hop.Err = err.Error()
	}
	c.Trace[len(c.Trace)-1] = hop
	if r.Observe != nil {
		r.Observe(c, hop)
	}
	if err != nil {
		return Result{Skill: c.Skill, Trace: c.Trace}, err
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return Result{Skill: c.Skill, Trace: c.Trace}, err
	}
	return Result{Skill: c.Skill, Output: raw, Trace: c.Trace}, nil
}

package apiapproval

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"git.julianfamily.org/keepassgo/internal/apitokens"
)

var (
	ErrRequestDenied       = errors.New("authorization request denied")
	ErrRequestCanceled     = errors.New("authorization request canceled")
	ErrRequestTimedOut     = errors.New("authorization request timed out")
	ErrRequestNotFound     = errors.New("authorization request not found")
	ErrBrokerNotConfigured = errors.New("authorization broker is not configured")
)

type Outcome string

// IsPermanent reports whether the decision needs a persisted policy rule.
func (o Outcome) IsPermanent() bool {
	return o == OutcomeAllowPermanent || o == OutcomeDenyPermanent
}

// Action identifies the user-visible purpose of an authorization request.
// It is presentation metadata and never becomes part of a permanent policy.
type Action string

const (
	OutcomeAllowOnce      Outcome = "allow-once"
	OutcomeDenyOnce       Outcome = "deny-once"
	OutcomeAllowPermanent Outcome = "allow-permanent"
	OutcomeDenyPermanent  Outcome = "deny-permanent"
	OutcomeCancel         Outcome = "cancel"

	// ActionRetrieveCredential identifies a request to return saved login data.
	ActionRetrieveCredential Action = "retrieve-credential"
	// ActionCreateEntry identifies a request to create a vault entry.
	ActionCreateEntry Action = "create-entry"
	// ActionUpdateEntry identifies a request to update a vault entry.
	ActionUpdateEntry Action = "update-entry"
)

// Details describes an authorization request without including secret values.
type Details struct {
	Action        Action
	TargetName    string
	TargetPath    []string
	ChangedFields []string
}

type Request struct {
	ID          string
	TokenID     string
	TokenName   string
	ClientName  string
	Operation   apitokens.Operation
	Resource    apitokens.Resource
	Details     Details
	RequestedAt time.Time
}

type Result struct {
	Outcome Outcome
	Rule    *apitokens.PolicyRule
}

type Broker struct {
	mu              sync.Mutex
	pending         map[string]*pendingRequest
	pendingInterval uint64
	queueRevision   uint64
	timeout         time.Duration
	now             func() time.Time
	nextID          func() string
	notify          func()
}

type pendingRequest struct {
	request Request
	done    chan Outcome
}

type idGenerator struct {
	mu      sync.Mutex
	counter int
}

func NewBroker(timeout time.Duration) *Broker {
	gen := &idGenerator{}
	return &Broker{
		pending: map[string]*pendingRequest{},
		timeout: timeout,
		now: func() time.Time {
			return time.Now().UTC()
		},
		nextID: func() string {
			return gen.Next()
		},
	}
}

func (g *idGenerator) Next() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.counter++
	return "approval-" + strconv.Itoa(g.counter)
}

func (b *Broker) Pending() []Request {
	b.mu.Lock()
	defer b.mu.Unlock()

	requests := make([]Request, 0, len(b.pending))
	for _, pending := range b.pending {
		requests = append(requests, cloneRequest(pending.request))
	}
	slices.SortFunc(requests, func(a, c Request) int {
		switch {
		case a.RequestedAt.Before(c.RequestedAt):
			return -1
		case a.RequestedAt.After(c.RequestedAt):
			return 1
		case a.ID < c.ID:
			return -1
		case a.ID > c.ID:
			return 1
		default:
			return 0
		}
	})
	return requests
}

// PendingInterval returns an opaque counter for the current uninterrupted
// nonempty interval, or zero if there are no pending requests. Each new
// interval gets a different counter; it carries no request data.
func (b *Broker) PendingInterval() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) == 0 {
		return 0
	}
	return b.pendingInterval
}

// QueueRevision advances on every insertion and removal, including when the
// last pending request is removed. It carries no request data.
func (b *Broker) QueueRevision() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.queueRevision
}

func (b *Broker) SetChangeNotifier(notify func()) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.notify = notify
}

func (b *Broker) Request(ctx context.Context, token apitokens.Token, op apitokens.Operation, resource apitokens.Resource) (Result, error) {
	return b.RequestWithDetails(ctx, token, op, resource, Details{})
}

// RequestWithDetails waits for a decision on a request with secret-safe
// presentation metadata.
func (b *Broker) RequestWithDetails(
	ctx context.Context,
	token apitokens.Token,
	op apitokens.Operation,
	resource apitokens.Resource,
	details Details,
) (Result, error) {
	if b == nil {
		return Result{}, ErrBrokerNotConfigured
	}

	pending := &pendingRequest{
		request: Request{
			ID:          b.nextID(),
			TokenID:     token.ID,
			TokenName:   token.Name,
			ClientName:  token.ClientName,
			Operation:   op,
			Resource:    cloneResource(resource),
			Details:     cloneDetails(details),
			RequestedAt: b.now(),
		},
		done: make(chan Outcome, 1),
	}

	b.mu.Lock()
	if len(b.pending) == 0 {
		b.pendingInterval++
	}
	b.pending[pending.request.ID] = pending
	b.queueRevision++
	notify := b.notify
	b.mu.Unlock()
	if notify != nil {
		notify()
	}

	defer func() {
		b.mu.Lock()
		delete(b.pending, pending.request.ID)
		b.queueRevision++
		notify := b.notify
		b.mu.Unlock()
		if notify != nil {
			notify()
		}
	}()

	timer := time.NewTimer(b.timeout)
	defer timer.Stop()

	select {
	case outcome := <-pending.done:
		result, err := resultForOutcome(pending.request, outcome)
		if err != nil {
			return result, err
		}
		return result, nil
	case <-timer.C:
		return Result{}, ErrRequestTimedOut
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
}

func (b *Broker) Resolve(id string, outcome Outcome) (Request, *apitokens.PolicyRule, error) {
	b.mu.Lock()
	pending, ok := b.pending[id]
	b.mu.Unlock()
	if !ok {
		return Request{}, nil, ErrRequestNotFound
	}

	rule, err := RuleFromDecision(pending.request, outcome)
	if err != nil {
		return Request{}, nil, err
	}

	select {
	case pending.done <- outcome:
	default:
	}
	return cloneRequest(pending.request), rule, nil
}

func resultForOutcome(request Request, outcome Outcome) (Result, error) {
	rule, err := RuleFromDecision(request, outcome)
	if err != nil {
		return Result{}, err
	}
	result := Result{Outcome: outcome, Rule: rule}
	switch outcome {
	case OutcomeAllowOnce, OutcomeAllowPermanent:
		return result, nil
	case OutcomeDenyOnce, OutcomeDenyPermanent:
		return result, ErrRequestDenied
	case OutcomeCancel:
		return result, ErrRequestCanceled
	default:
		return Result{}, fmt.Errorf("unsupported approval outcome %q", outcome)
	}
}

func RuleFromDecision(request Request, outcome Outcome) (*apitokens.PolicyRule, error) {
	switch outcome {
	case OutcomeAllowPermanent:
		rule := apitokens.PolicyRule{
			Effect:    apitokens.EffectAllow,
			Operation: request.Operation,
			Resource:  cloneResource(request.Resource),
		}
		return &rule, nil
	case OutcomeDenyPermanent:
		rule := apitokens.PolicyRule{
			Effect:    apitokens.EffectDeny,
			Operation: request.Operation,
			Resource:  cloneResource(request.Resource),
		}
		return &rule, nil
	case OutcomeAllowOnce, OutcomeDenyOnce, OutcomeCancel:
		return nil, nil
	default:
		return nil, fmt.Errorf("unsupported approval outcome %q", outcome)
	}
}

func cloneRequest(request Request) Request {
	request.Resource = cloneResource(request.Resource)
	request.Details = cloneDetails(request.Details)
	return request
}

func cloneResource(resource apitokens.Resource) apitokens.Resource {
	resource.Path = slices.Clone(resource.Path)
	return resource
}

func cloneDetails(details Details) Details {
	details.TargetPath = slices.Clone(details.TargetPath)
	details.ChangedFields = slices.Clone(details.ChangedFields)
	return details
}

package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/contract"
	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/project"
	"github.com/seha-framework/seha-core-go/schema"
	"github.com/seha-framework/seha-core-go/unit"
)

// UnitEnv names the unit a process runs as; empty means the gateway.
const UnitEnv = "SEHA_UNIT_NAME"

// SocketPath is where a unit listens.
func SocketPath(root, name string) string {
	return filepath.Join(root, "var", "run", name+".sock")
}

// setupUnits resolves which unit this process is and installs delegating
// handlers on the gateway for routes owned by other units.
func (k *Kernel) setupUnits(root, self string) error {
	m, err := project.Load(root)
	if err != nil {
		return err
	}
	k.project = m.Project.Name
	k.uiKind = m.UI.Kind
	gw := m.Gateway().Name
	if self == "" {
		self = gw
	}
	if _, ok := m.Unit(self); !ok {
		return fmt.Errorf("%s=%q is not declared in seha.toml", UnitEnv, self)
	}
	k.unitName, k.isGateway = self, self == gw
	remote := map[string]bool{}
	for _, r := range k.contract.Routes {
		owner := r.Unit
		if owner == "" {
			owner = gw
		}
		if _, ok := m.Unit(owner); !ok {
			return fmt.Errorf("route %s: unit %q is not declared in seha.toml", r.ID, owner)
		}
		r.Unit = owner
		if k.isGateway && owner != gw {
			remote[owner] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(k.contract.Models)) {
		owner := k.contract.Models[name].Unit
		if owner == "" {
			continue
		}
		if _, ok := m.Unit(owner); !ok {
			return fmt.Errorf("model %s: unit %q is not declared in seha.toml", name, owner)
		}
		if k.isGateway && owner != gw {
			remote[owner] = true
		}
	}
	if len(remote) > 0 || !k.isGateway {
		tok, err := unit.DecodeToken(os.Getenv(unit.TokenEnv))
		if err != nil {
			return fmt.Errorf("%s: %w (lode run sets it)", unit.TokenEnv, err)
		}
		k.unitToken = tok
	}
	if !k.isGateway {
		return nil
	}
	k.clients = map[string]*unit.Client{}
	for name := range remote {
		k.clients[name] = &unit.Client{Path: SocketPath(root, name), Token: k.unitToken}
	}
	for _, r := range k.contract.Routes {
		if r.Unit != gw {
			k.handlers[r.Handler] = k.delegate(r)
		}
	}
	return nil
}

// CheckUnits asks every unit the gateway delegates to for the operations it
// serves, waiting up to wait for each to answer, and refuses a unit that
// misses a route given to it or an operation of a model it serves.
func (k *Kernel) CheckUnits(ctx context.Context, wait time.Duration) error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(k.clients)) {
		var want []string
		for _, r := range k.contract.Routes {
			if r.Unit == name {
				want = append(want, r.ID)
			}
		}
		for _, m := range slices.Sorted(maps.Keys(k.contract.Models)) {
			if k.contract.Models[m].Unit == name {
				for _, op := range []string{"find", "list", "create", "update", "delete"} {
					want = append(want, "model:"+m+"."+op)
				}
			}
		}
		deadline := time.Now().Add(wait)
		var ops []string
		var err error
		for {
			if ops, err = k.clients[name].Ops(ctx, 2*time.Second); err == nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil {
			errs = append(errs, i18n.Errorf("unit %s is unreachable: %v", name, err))
			continue
		}
		var missing []string
		for _, w := range want {
			if !slices.Contains(ops, w) {
				missing = append(missing, w)
			}
		}
		if len(missing) > 0 {
			errs = append(errs, i18n.Errorf("unit %s does not serve %s", name, strings.Join(missing, ", ")))
		}
	}
	return errors.Join(errs...)
}

// owns reports whether this process serves the route itself.
func (k *Kernel) owns(r *contract.Route) bool { return r.Unit == k.unitName }

// Op serves one operation of this unit that no route declares, such as the
// model:<m>.* operations of a model served here.
type Op func(ctx context.Context, input json.RawMessage) (any, error)

// HandleOp registers an operation served when this process runs as a unit.
func (k *Kernel) HandleOp(name string, op Op) {
	if k.ops == nil {
		k.ops = map[string]Op{}
	}
	k.ops[name] = op
}

// IsGateway reports whether this process is the gateway.
func (k *Kernel) IsGateway() bool { return k.isGateway }

// UnitName is the unit this process serves.
func (k *Kernel) UnitName() string { return k.unitName }

// CallUnit runs an operation of another unit from the gateway: no principal
// is sent, and the unit's errors come back as catalogue errors.
func (k *Kernel) CallUnit(ctx context.Context, name, op string, input any) (json.RawMessage, error) {
	cl := k.clients[name]
	if cl == nil {
		return nil, Fail("system.unavailable", "").Wrap(fmt.Errorf("no client for unit %q", name))
	}
	in, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	timeout := max(k.cfg.Server.WriteTimeout.D()-time.Second, time.Second)
	resp, err := cl.Call(ctx, unit.Request{Op: op, Input: in}, timeout)
	if err != nil {
		return nil, Fail("system.unavailable", "").Wrap(err)
	}
	if !resp.OK {
		return nil, unitFailure(resp.Error)
	}
	return resp.Data, nil
}

// unitFailure turns a unit's error into a catalogue error; an unknown kind
// becomes system.fault.
func unitFailure(ue *unit.Error) *Error {
	kind := "system.fault"
	if ue != nil {
		if _, known := catalog[ue.Kind]; known {
			kind = ue.Kind
		}
	}
	e := Fail(kind, "")
	if ue != nil && len(ue.Fields) > 0 {
		var f []schema.FieldError
		if json.Unmarshal(ue.Fields, &f) == nil {
			e.Fields = f
		}
	}
	return e
}

// delegate forwards a fully checked call to the owning unit. The gateway has
// already authenticated, authorized and validated the input; the output is
// validated again by the normal pipeline.
func (k *Kernel) delegate(r *contract.Route) Handler {
	return func(c *Call) (any, error) {
		in, err := json.Marshal(c.input)
		if err != nil {
			return nil, err
		}
		req := unit.Request{Op: r.ID, Trace: c.Trace, Params: c.Params, Query: c.Query, Input: in}
		if c.Principal != nil {
			req.Principal = &unit.Principal{Subject: c.Principal.Subject, Scopes: c.Principal.Scopes, Expires: c.Principal.ExpiresAt}
		}
		timeout := max(k.cfg.Server.WriteTimeout.D()-time.Second, time.Second)
		resp, err := k.clients[r.Unit].Call(c.ctx, req, timeout)
		if err != nil {
			var ue *unit.Error
			if errors.As(err, &ue) {
				return nil, Fail(ue.Kind, "")
			}
			return nil, Fail("system.unavailable", "").Wrap(err)
		}
		if !resp.OK {
			return nil, unitFailure(resp.Error)
		}
		if resp.Page != nil {
			c.list = resp.Page
		}
		return resp.Data, nil
	}
}

// serveUnit serves this process's routes to the gateway (: the input
// is validated again here).
func (k *Kernel) serveUnit(ctx context.Context, root string) error {
	l, err := unit.Listen(SocketPath(root, k.unitName))
	if err != nil {
		return err
	}
	hs := map[string]unit.Handler{}
	for _, r := range k.contract.Routes {
		if !k.owns(r) {
			continue
		}
		h := k.handlers[r.Handler]
		hs[r.ID] = func(ctx context.Context, req *unit.Request) (any, error) {
			c := &Call{ctx: ctx, Route: r, Trace: req.Trace, Params: req.Params, Query: req.Query}
			if req.Principal != nil {
				c.Principal = &Principal{Subject: req.Principal.Subject, Scopes: req.Principal.Scopes, ExpiresAt: req.Principal.Expires}
			} else if r.Access != contract.AccessPublic {
				return nil, &unit.Error{Kind: "auth.missing", Message: "no principal"}
			}
			if r.Input != nil {
				v, err := parseStrict(req.Input, k.cfg.Server.JSONMaxDepth)
				if err != nil {
					return nil, &unit.Error{Kind: "request.malformed", Message: "invalid input"}
				}
				out, ferrs := r.Input.Validate(v)
				if ferrs != nil {
					f, _ := json.Marshal(ferrs)
					return nil, &unit.Error{Kind: "input.invalid", Message: "invalid input", Fields: f}
				}
				c.input = out
			}
			res, err := h(c)
			if err != nil {
				var ke *Error
				if errors.As(err, &ke) {
					k.log.Warn("unit handler error", "route", r.ID, "kind", ke.Kind, "trace", req.Trace)
					return nil, &unit.Error{Kind: ke.Kind, Message: ke.Kind}
				}
				k.log.Error("unit handler failed", "route", r.ID, "trace", req.Trace, "error", err.Error())
				return nil, err
			}
			if c.list != nil {
				return unit.Paged{Data: res, Page: *c.list}, nil
			}
			return res, nil
		}
	}
	for name, op := range k.ops {
		hs[name] = func(ctx context.Context, req *unit.Request) (any, error) {
			res, err := op(ctx, req.Input)
			if err != nil {
				var ke *Error
				if errors.As(err, &ke) {
					var f json.RawMessage
					if len(ke.Fields) > 0 {
						f, _ = json.Marshal(ke.Fields)
					}
					return nil, &unit.Error{Kind: ke.Kind, Message: ke.Kind, Fields: f}
				}
				k.log.Error("unit operation failed", "op", name, "trace", req.Trace, "error", err.Error())
				return nil, err
			}
			return res, nil
		}
	}
	k.log.Info("unit started", "unit", k.unitName, "routes", len(hs))
	return (&unit.Server{Token: k.unitToken, Handlers: hs}).Serve(ctx, l)
}

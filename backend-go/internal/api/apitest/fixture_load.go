package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func fixtureErrorf(format string, args ...any) error {
	return fmt.Errorf("apitest: "+format, args...)
}

// parseFixture decodes one recorded case. Numbers stay tokens, and every
// step's request body is decoded once with its key order kept.
func parseFixture(raw []byte) (*Fixture, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var fx Fixture
	if err := dec.Decode(&fx); err != nil {
		return nil, fixtureErrorf("parse fixture: %v", err)
	}
	if fx.Module != Module {
		return nil, fixtureErrorf("fixture says module %q, run for %q", fx.Module, Module)
	}
	err := WalkSteps(fx.Steps, func(s *Step) error {
		if len(s.JSON) != 0 {
			s.hasJSON = true
			body, err := decodeOrdered(s.JSON)
			if err != nil {
				return fixtureErrorf("step %q: bad json: %v", s.Name, err)
			}
			s.body = body
		}
		if len(s.Form) != 0 {
			form, err := decodeOrdered(s.Form)
			if err != nil {
				return fixtureErrorf("step %q: bad form: %v", s.Name, err)
			}
			obj, ok := form.(*object)
			if !ok {
				return fixtureErrorf("step %q: form must be an object", s.Name)
			}
			for _, k := range obj.keys {
				s.fields = append(s.fields, FormField{Key: k, Value: asString(obj.vals[k])})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &fx, nil
}

// WalkSteps visits every step of a case in execution order — a step, then
// the trigger steps of its SSE spec — the order the generator iterates them.
func WalkSteps(steps []Step, fn func(*Step) error) error {
	for i := range steps {
		s := &steps[i]
		if err := fn(s); err != nil {
			return err
		}
		if s.SSE != nil {
			if err := WalkSteps(s.SSE.Trigger, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

var httpMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true}

// validateFixture checks what the replay engine relies on: unique step
// names, known actors, HTTP methods, and every {var} captured before use.
func validateFixture(fx *Fixture) error {
	if _, err := time.Parse(time.RFC3339, fx.FixedNow); err != nil {
		return fixtureErrorf("%s: fixed_now %q is not RFC 3339", fx.Case, fx.FixedNow)
	}
	if IsFindingCase(fx.Case) != (fx.Finding != "") {
		return fixtureErrorf("%s: a bl<NN>_* case carries a finding and only such a case does (finding %q)", fx.Case, fx.Finding)
	}
	principals := map[string]bool{}
	for _, p := range fx.Principals {
		if p.PrincipalKey == "" || p.PrincipalKey == "anonymous" {
			return fixtureErrorf("%s: bad principal key %q", fx.Case, p.PrincipalKey)
		}
		if principals[p.PrincipalKey] {
			return fixtureErrorf("%s: principal %q listed twice", fx.Case, p.PrincipalKey)
		}
		principals[p.PrincipalKey] = true
	}
	names, defined := map[string]bool{}, map[string]bool{}
	err := WalkSteps(fx.Steps, func(s *Step) error {
		if names[s.Name] {
			return fixtureErrorf("%s: duplicate step name %q", fx.Case, s.Name)
		}
		names[s.Name] = true
		actor := s.Actor
		if actor == "" {
			actor = "anonymous"
		}
		plain := s.SSE == nil && s.Stub == nil && !s.Restart
		if plain || s.SSE != nil {
			if !httpMethods[strings.ToUpper(s.Method)] {
				return fixtureErrorf("%s: step %q: method %q", fx.Case, s.Name, s.Method)
			}
		}
		if actor != "anonymous" && !principals[actor] {
			return fixtureErrorf("%s: step %q: actor %q is not in principals", fx.Case, s.Name, actor)
		}
		if s.Restart && (s.SSE != nil || s.Stub != nil) {
			return fixtureErrorf("%s: step %q: a restart step is not an sse or stub step", fx.Case, s.Name)
		}
		check := func(where, value string) error {
			for _, m := range placeholderRe.FindAllStringSubmatch(value, -1) {
				v := m[1]
				if v == "password" {
					if actor == "anonymous" {
						return fixtureErrorf("%s: step %q: {password} needs an actor", fx.Case, s.Name)
					}
					continue
				}
				if !defined[v] {
					return fixtureErrorf("%s: step %q: {%s} is used before any capture defines it", fx.Case, s.Name, v)
				}
			}
			return nil
		}
		if err := check("path", s.Path); err != nil {
			return err
		}
		for _, v := range s.Headers {
			if err := check("header", v); err != nil {
				return err
			}
		}
		for _, f := range s.fields {
			if err := check("form", f.Value); err != nil {
				return err
			}
		}
		var walk func(v any) error
		walk = func(v any) error {
			switch x := v.(type) {
			case string:
				return check("json", x)
			case *object:
				for _, k := range x.keys {
					if err := walk(x.vals[k]); err != nil {
						return err
					}
				}
			case []any:
				for _, item := range x {
					if err := walk(item); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := walk(s.body); err != nil {
			return err
		}
		for v := range s.Capture {
			defined[v] = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, e := range fx.Expected {
		if !names[e.Name] {
			return fixtureErrorf("%s: expected response %q has no step", fx.Case, e.Name)
		}
	}
	return nil
}

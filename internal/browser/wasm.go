//go:build js && wasm

package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"syscall/js"
)

const Enabled = true

func bridge() js.Value { return js.Global().Get("laevitasBrowser") }
func Current(origin string) (Session, bool) {
	var s Session
	if json.Unmarshal([]byte(bridge().Get("session").String()), &s) != nil {
		return s, false
	}
	return s, valid(s, origin)
}
func Load(key string) []byte       { return []byte(bridge().Call("load", key).String()) }
func Save(key string, data []byte) { bridge().Call("save", key, string(data)) }
func Clear()                       { bridge().Call("clear") }

func CurrentOAuth(origin string) (OAuthToken, bool) {
	var t OAuthToken
	raw := bridge().Call("getOAuth", origin).String()
	if strings.TrimSpace(raw) == "" {
		return t, false
	}
	if json.Unmarshal([]byte(raw), &t) != nil {
		return t, false
	}
	return t, validOAuth(t, origin)
}

func SaveOAuth(tok OAuthToken) {
	data, err := json.Marshal(tok)
	if err != nil {
		return
	}
	bridge().Call("saveOAuth", string(data))
}

func ClearOAuth(origin string) {
	bridge().Call("clearOAuth", origin)
}

func StartOAuthLogin(ctx context.Context, origin string) (string, error) {
	type result struct {
		scope string
		err   error
	}
	ch := make(chan result, 1)
	var ok, bad js.Func
	var once sync.Once
	release := func() {
		once.Do(func() {
			ok.Release()
			bad.Release()
		})
	}
	ok = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer release()
		scope := ""
		if len(args) > 0 && args[0].Type() == js.TypeString {
			scope = strings.TrimSpace(args[0].String())
		}
		ch <- result{scope: scope}
		return nil
	})
	bad = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer release()
		msg := "OAuth sign-in could not be started"
		if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
			if m := args[0].Get("message"); m.Type() == js.TypeString && strings.TrimSpace(m.String()) != "" {
				msg = strings.TrimSpace(m.String())
			} else if args[0].Type() == js.TypeString && strings.TrimSpace(args[0].String()) != "" {
				msg = strings.TrimSpace(args[0].String())
			}
		}
		ch <- result{err: fmt.Errorf("%s", msg)}
		return nil
	})
	bridge().Call("startOAuthLogin", origin).Call("then", ok).Call("catch", bad)
	select {
	case r := <-ch:
		return r.scope, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func Login(ctx context.Context, origin string) (Session, error) {
	type result struct {
		raw string
		err error
	}
	ch := make(chan result, 1)
	var ok, bad js.Func
	var once sync.Once
	release := func() {
		once.Do(func() {
			ok.Release()
			bad.Release()
		})
	}
	ok = js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer release()
		ch <- result{raw: args[0].String()}
		return nil
	})
	bad = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		defer release()
		ch <- result{err: fmt.Errorf("wallet sign-in was cancelled or unavailable")}
		return nil
	})
	bridge().Call("login", origin).Call("then", ok).Call("catch", bad)
	select {
	case r := <-ch:
		var s Session
		if r.err != nil {
			return s, r.err
		}
		if json.Unmarshal([]byte(r.raw), &s) != nil || !valid(s, origin) {
			return s, fmt.Errorf("invalid browser wallet session")
		}
		return s, nil
	case <-ctx.Done():
		return Session{}, ctx.Err()
	}
}

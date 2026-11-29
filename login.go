package main

import (
	"strings"

	"github.com/egoist/mygo"
)

// loginItem is whether Faro opens when the person logs in: the system keeps
// it (System Settings > General > Login Items), not Faro's own settings, so
// that turning it off there is seen here too.
type loginItem interface {
	On() bool
	Set(on bool) error
}

// systemLogin is the Mac's own login item for the app. What it says is read
// once and after each change: asking the system on every frame is not free.
type systemLogin struct {
	known, on bool
}

func (s *systemLogin) On() bool {
	if !s.known {
		s.on, s.known = mygo.App.OpenAtLogin(), true
	}
	return s.on
}

func (s *systemLogin) Set(on bool) error {
	err := mygo.App.SetOpenAtLogin(on)
	s.known = false // as the system now has it, whatever was asked
	return err
}

// loginError says in the interface's words why the login item was not set.
func loginError(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "Login Items"):
		return "还需要你允许：系统设置 → 通用 → 登录项，打开 Faro"
	case strings.Contains(msg, "app bundle"):
		return "开发版不能设为开机自启，装进「应用程序」的 Faro 才可以"
	}
	return "没能设为开机自启：" + msg
}

package api

import (
	"net/http"
	"strings"
)

// Select resolves a qualified name by reference. A bare name matches a managed
// app's key first, then falls back to the reference name if no key matches.
// It returns 200 for one match, 404 for none, or 409 for multiple matches at the deciding step.
func Select(apps []App, name string) (App, int) {
	if strings.Contains(name, ":") {
		return selectOne(apps, func(a App) bool { return name == a.Ref.Kind+":"+a.Ref.Name })
	}
	if a, code := selectOne(apps, func(a App) bool { return a.AppKey != "" && a.AppKey == name }); code != http.StatusNotFound {
		return a, code
	}
	return selectOne(apps, func(a App) bool { return a.Ref.Name == name })
}

func selectOne(apps []App, match func(App) bool) (App, int) {
	var found []App
	for _, a := range apps {
		if match(a) {
			found = append(found, a)
		}
	}
	if len(found) == 0 {
		return App{}, http.StatusNotFound
	}
	if len(found) > 1 {
		return App{}, http.StatusConflict
	}
	return found[0], http.StatusOK
}

package workbench

import "nowt/internal/auth"

func setAPIKeyHelper(name, val string) (bool, error) {
	return auth.NewStore("").SetAPIKey(name, val)
}

package workbench

import "freehand/internal/auth"

func setAPIKeyHelper(name, val string) (bool, error) {
	return auth.NewStore("").SetAPIKey(name, val)
}

//go:build !module_dev

package agent

import (
	"context"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
)

func configuredModuleSource() moduleSource { return officialModuleSource() }

func devCrossSourceManaged(source moduleSource, instance moduleRuntime) (map[string]managedModule, moduleSource, bool) {
	return nil, source, false
}

func devFallbackUninstallOffer(ctx context.Context, source moduleSource, offer *moduleOffer, target nginxmodule.Target, originalErr error) (string, error) {
	return "", originalErr
}

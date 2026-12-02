package deploy

import (
	"context"
	"fmt"
)

// statefulDropBlocker is the refusal for a request that would apply a release of a designated app whose manifest does not
// make it a stateful Compose app.
func statefulDropBlocker(app string) string {
	return fmt.Sprintf("stateful app %s must stay a stateful Compose app; keep kind: compose and stateful: true, or have an admin run berthy stateful clear %s", app, app)
}

// refuseStatefulDrop refuses req when the environment holds the app's stateful designation and req's manifest does not
// make the app a stateful Compose app, whatever the kind of the request or of the app. req is the resolved request: a
// rollback's release, a kept version's manifest, an adoption's manifest. --allow-recreate does not lift it.
func (c *Controller) refuseStatefulDrop(ctx context.Context, req Request) error {
	if c.Store == nil {
		return nil // without a store nothing is ever designated
	}
	if a, ok := req.Manifest.Apps[req.App]; ok && a.Kind == "compose" && a.Stateful {
		return nil
	}
	designated, err := c.Store.IsStateful(ctx, req.App)
	if err != nil {
		return err
	}
	if designated {
		return Refusal(statefulDropBlocker(req.App))
	}
	return nil
}

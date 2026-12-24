// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import "context"

// Test hooks for engine_test.

const RetryMin = retryMin

var RevisionOf = revisionOf

// WhileBusy runs fn on the engine goroutine, so events arriving meanwhile
// queue up as they would behind a slow reconcile.
func (e *Engine) WhileBusy(fn func()) {
	e.do(context.Background(), func(*Engine) error { fn(); return nil })
}

package quonfig

import evalcore "github.com/quonfig/sdk-go/v2/evalcore"

// goldenSeedEvaluator replaces the client's evaluator with one whose random
// source (weighted values without a hash property) has a fixed seed, so the
// golden stream is reproducible.
func goldenSeedEvaluator(c *Client, seed int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evaluator = &runtimeEvaluator{
		shared: evalcore.NewEvaluatorWithSeed(&sharedConfigStoreAdapter{store: c.store}, seed),
	}
}

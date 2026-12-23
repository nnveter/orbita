package main

// Background work on Windows, where a console program ends with its window.
// "-detach" starts a keeper without a window: it runs the agent, starts it
// again when it stops and writes agent.log. On other systems systemd, launchd
// or the shell do the same.

// detachedEnv tells a copy of this program its part: "keeper" or "worker".
const detachedEnv = "ORBITA_DETACHED"

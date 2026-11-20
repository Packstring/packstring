// Package supervisor starts and stops llama-swap as a child process and
// watches its health. See docs/MVP-SPEC.md §6.1.
//
// On Windows the child runs inside a Job Object with "kill on close", so
// llama-swap and every llama-server it spawned die with it, and none are
// left running when the app exits or crashes. Service mode (kardianos/service)
// comes later; it will satisfy the same Controller interface.
package supervisor

// Package integration runs the real prism binary against a fake cluster.
//
// Unit tests check prism's pieces; these check that they still meet:
// `prism up` starts a daemon, the daemon starts tunnels, the router sends
// a client's request through scrubbing to the right tunnel, the gateway's
// reply comes back with its usage recorded and logged, and `prism down`
// leaves nothing running. The cluster is faketsh (a tsh whose tunnels
// lead to fakeGateway) and the gateway, which runs in the test process
// so each test can see exactly what prism sent.
//
// Nothing here reaches a real cluster, a real tsh or the user's own
// prism: every test gets a scratch HOME, XDG_CONFIG_HOME and
// TELEPORT_HOME, a PATH with only the fakes ahead of the system
// directories, and a router port of its own.
//
// The tests are Unix-only: the daemon detaches with Unix sessions, and
// the fakes go on a Unix PATH. Windows gets vet and a build in CI.
package integration

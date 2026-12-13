# Profile connection checks on the Go API stand

`POST /api/profiles/{id}/test-connect` checks services selected from a stored profile.
It requires an authenticated operator or a token with `profiles:write`. Additional
operation restrictions still apply. The caller cannot supply a target in the body.

## Approve a service

Set `ICESLAB_STAND_PROFILE_CONNECT_PEERS` in the environment of the
`iceslab api-stand` process. Restart the process after changing it.
The following example uses documentation addresses only.

```json
{"service.example:443":"192.0.2.10:443","[2001:db8::10]:8443":"[2001:db8::20]:8443"}
```

Each key must match the effective endpoint and port after profile and host
overrides. Each value is a literal IP and the same port. Only include services
you administer. The stand does not resolve names through DNS. It reads the
mapping once at startup. An omitted or empty setting permits no connections.
An invalid setting prevents startup.

## Interpret results

- A missing profile returns HTTP 404. A profile without targets returns HTTP
  200 with `{"results":[]}`.
- HTTP 200 can include failed checks. Inspect each result's `ok` field. A target
  outside the approved mapping returns the same generic failure as an
  unreachable service. Check the mapping before diagnosing an outage.
- TLS checks validate the certificate against the configured SNI or endpoint
  name. A successful handshake does not establish application-level access.
- For Hysteria, AmneziaWG and Mieru the check only covers TCP reachability.
  It cannot confirm UDP availability or a successful client session.
- Each request runs at most eight concurrent checks, with a five-second
  deadline per check. Results retain the target order.

The local integration tests in `parity/profile_connect_binding_native_test.go`
exercise an approved loopback service and verify that an unapproved host
override cannot reach the listener.

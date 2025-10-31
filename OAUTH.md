# Unified OAuth Architecture & Test Coverage

## Overview
The unified OAuth layer provides a consistent flow for multiple providers (currently Google implemented) behind a single service (`OAuthService`) and HTTP handler set. It introduces a capability abstraction to decouple internal permission semantics from raw provider scopes and supports automatic account linking/creation.

## Core Components
- `OAuthService` (`domain/oauth/service.go`): Orchestrates auth URL generation, state signing, callback handling, user resolution, identity persistence, token storage, and JWT issuance.
- Provider Adapters (e.g. `GoogleAdapter`): Strategy implementations responsible for provider-specific authorization URL construction, token exchange, and profile normalization.
- `StateSigner` (`state_signer.go`): HMAC-SHA256 signing & verification for anti-tamper + expiry control of serialized state payloads.
- Identity Repository: Persists provider linkage records (`UserIdentity`) enabling idempotent linking and login flows.
- Token Repository: Stores OAuth tokens (access/refresh + scopes) for future refresh operations.

## State Payload
```
rawState: {
  Nonce          string
  Provider       string
  UserID         *int64   (optional explicit linking target)
  Capabilities   []Capability
  RedirectAfter  string
  IssuedAtUnix   int64
  ExpiresAtUnix  int64
}
```
Serialized JSON is Base64URL encoded then signed: `b64(payload).hex(hmac)`.

## Callback Resolution Algorithm (Condensed)
1. Verify & decode state; compare provider.
2. Adapter handles code -> tokens -> userinfo -> `AuthResult`.
3. Resolve user in order:
   - Explicit `UserID` (link scenario) if present.
   - Existing identity (provider + provider_user_id).
   - Existing user by email/username match.
   - Else create new user (deterministic MD5 placeholder password based on providerUserID+email for legacy auth coexistence).
4. Upsert identity (idempotent).
5. Store token (best-effort).
6. Issue JWT (HS256) containing `user_name`, `iss`=userID, `exp`.
7. Merge requested capabilities with those inferred from returned scopes.

## Capabilities vs Scopes
Capabilities provide a stable internal contract (e.g., `profile_basic`). Adapters map provider scope lists back into capabilities to prevent direct scope coupling.

## Test Coverage Summary (See `domain/oauth/state_signer_test.go`)
| Area | Scenario | Assertions |
|------|----------|------------|
| StateSigner | Round trip | Signed state verifies; fields preserved |
| StateSigner | Expiry | Expired state rejected |
| GenerateAuthURL | Happy path | URL contains state; expiry in future; state verifies |
| HandleCallback | New user | Creates user, identity, token; `NewUser=true`; JWT issued |
| HandleCallback | Existing identity | Reuses user; `NewUser=false` |
| HandleCallback | Existing user by email | Creates identity; reuses user; `NewUser=false` |
| HandleCallback | Bad state signature | Fails early |
| HandleCallback | Provider mismatch | Fails with mismatch error |

All tests run via:
```
go test ./domain/oauth -count=1
```
(Last recorded run: all passing.)

## In-Memory Test Harness
File `oauth_test_mocks.go` supplies deterministic, thread-safe in-memory implementations for:
- `IdentityRepository`
- `repository.IUser`
- `TokenRepository`
- `fakeAdapter` provider (configurable `AuthResult`)

These allow fast, isolated unit tests without database/network dependencies.

## Extending to New Providers
1. Implement `OAuthProviderAdapter` methods:
   - `Name`, `Capabilities`, `BuildAuthURL`, `HandleCallback`, `MapScopesToCapabilities`.
2. Register adapter when constructing `OAuthService`.
3. Add provider name to HTTP handler configuration / feature flag exposure.
4. Extend capability mapping for any new scopes.
5. Add adapter-specific tests (can reuse in-memory scaffolding with minimal changes).

## Refresh Strategy (Implemented)
`RefreshIfNeeded(userID, provider)` executes a proactive refresh when:
* A token record exists for `(userID, provider)`
* Token has a non-nil `ExpiresAt`
* Expiry is within a 5 minute threshold (`time.Until(ExpiresAt) <= 5m`)
* A `RefreshToken` value is present

Flow:
1. Load existing token via `tokenRepo.GetToken`.
2. Skip if no expiry, outside threshold, or missing refresh token.
3. Pass shallow copy of token to adapter `RefreshToken` (adapter may modify fields).
4. Merge non-empty fields from refreshed token back into stored token (preserving unchanged values).
5. Best-effort persist via `UpsertToken` (errors ignored; caller sees only adapter error).

Edge Cases Covered in Tests:
* No repo configured (no-op).
* No token found (no-op).
* Not near expiry (skip).
* Missing refresh token (skip).
* Adapter returns updated access token & new expiry (persist).
* Adapter error propagates.

Rationale: A fixed pre-expiry window (5m) avoids burst refresh storms at exact expiry while keeping token valid for upcoming API calls initiated by UI actions.

## Token Struct Unification
Previously there was a duplicated `OAuthToken` type inside the oauth service layer. This was removed; all adapters and repositories now uniformly use `model.OAuthToken` (single source of truth). Benefits:
* Eliminates field divergence risk.
* Simplifies adapter implementation signatures.
* Reduces marshaling/translation overhead.

## Redirect-Based Callback Flow
If state includes `RedirectAfter`, the HTTP callback handler (`/auth/oauth/callback`) will return an HTML page that performs a client-side redirect to that URL, attaching authentication artifacts in the URL fragment:

`#jwt=<token>&provider=<p>&new=<bool>&linked=<bool>`

Reason for fragment usage: Avoids leaking JWT to intermediary servers/logs (fragment not sent in HTTP request). Frontend code can parse `window.location.hash`, store the JWT, then clear the fragment (e.g. by `history.replaceState`). Add `?raw=1` to force JSON response instead of HTML redirect.

## Capability Mapping Details
Current capability to Google scope mapping:

| Capability | Google Scopes | Purpose |
|------------|---------------|---------|
| `profile_basic` | `openid`, `email`, `profile` | Basic identity profile & email verification. |
| `youtube_read` | `https://www.googleapis.com/auth/youtube.readonly` | Read channel & video metadata (no writes). |
| `youtube_upload` | `https://www.googleapis.com/auth/youtube.upload` | Upload new videos. |
| `youtube_manage` | `https://www.googleapis.com/auth/youtube` | Broad management (update / manage resources). Use sparingly. |
| `youtube_secure` | `https://www.googleapis.com/auth/youtube.force-ssl` | Elevated secure operations (e.g., some write endpoints requiring force-ssl). |

Notes:
* Request the minimal set needed. Prefer progressive enhancement: start with `youtube_read`; request `youtube_upload` only when user initiates an upload workflow.
* `youtube_manage` is a superset; avoid combining it with narrower capabilities unless necessary.
* Returned token scopes are re-mapped via adapter `MapScopesToCapabilities` to recompute capability list server-side.

## Future Enhancements (Not Yet Implemented)
- Adapter-level real refresh token exchange for Google (currently placeholder simply echoes token unless real config is wired to Google's token endpoint).
- Revocation endpoint integration.
- Stronger password handling / migration away from deterministic MD5 placeholder.
- Extended capability taxonomy (e.g., content publish, analytics read).
- Identity unlink & audit trail.
- Secret rotation for state/JWT.

## Operational Notes
- Feature flag `OAUTH_UNIFIED_ENABLED` gates unified endpoints (ensures safe incremental rollout).
- JWT issuance currently relies on `utils.GenerateToken` (HS256). Ensure secret length >= 32 bytes in production.
- HMAC state TTL configurable at service construction.

### Enabling Unified OAuth Locally

1. Populate (or update) the following environment variables (see `config.env.example`):
   - `OAUTH_UNIFIED_ENABLED=true`
   - `OAUTH_REDIRECT_BASE=https://localhost:10001` (must match the external URL the browser uses)
   - `GOOGLE_CLIENT_ID` / `GOOGLE_CLIENT_SECRET` (from Google Cloud Console)
   - `OAUTH_STATE_SECRET` (optional; falls back to app secret — prefer a 32+ byte random value)
2. Add `https://localhost:10001/auth/oauth/callback` to the Authorized redirect URIs in your Google OAuth client config.
3. Start the server (HTTPS recommended so Google redirect origin matches if using secure frontends).
4. Verify providers: `curl -k https://localhost:10001/auth/oauth/providers`.
5. Generate an auth URL:
   ```bash
   curl -sk -H 'Content-Type: application/json' \
     -d '{"provider":"google","capabilities":["profile_basic"],"redirect_after":"https://localhost:4201/oauth/callback"}' \
     https://localhost:10001/auth/oauth/url
   ```
6. Open the returned URL in a browser, finish consent; observe redirect with fragment carrying `jwt` etc.

Troubleshooting quick list:
| Error | Cause | Fix |
|-------|-------|-----|
| `google_not_configured` | Missing client ID/secret or redirect base | Set env vars & restart |
| 404 on `/auth/oauth/url` | Feature flag off | Export `OAUTH_UNIFIED_ENABLED=true` |
| `provider mismatch in state` | Mixed state/provider params | Use provider encoded in state only |
| `exchange_failed` | Invalid code / redirect URI mismatch | Ensure redirect URI exactly matches Google config |

### Relative Redirect Handling (`OAUTH_FRONTEND_BASE`)
If your frontend (SPA) is served from a different origin than the API and you prefer to supply a relative `redirect_after` (e.g. `"/youtube/account"`) instead of a full URL, set:

```
OAUTH_FRONTEND_BASE=https://localhost:4201
```

Behavior:
* During auth URL generation, any `redirect_after` starting with `/` and lacking a scheme is rewritten to `<OAUTH_FRONTEND_BASE><redirect_after>`.
* During callback, if the stored state contains a relative path, the same normalization is applied before issuing the HTML redirect.

Example request body:
```
{"provider":"google","capabilities":["profile_basic"],"redirect_after":"/youtube/account"}
```
Final browser redirect (fragment omitted):
```
https://localhost:4201/youtube/account#jwt=...
```
If `OAUTH_FRONTEND_BASE` is unset, relative paths are left unchanged (and the browser will treat them as belonging to the API origin, often causing 404s if that path is client-side only). Provide an absolute URL instead in that scenario.

### Automatic YouTube Account Provisioning (Unified Flow)
When the unified OAuth callback succeeds for a provider and the resulting capability set contains any YouTube capability (`youtube_read`, `youtube_upload`, `youtube_manage`, `youtube_secure`), the service will automatically ensure a `YouTubeAccount` record exists (if a YouTube account repository was wired at startup):

Behavior:
1. If no active YouTube account exists for the user, a new account is created and marked active using the returned Google access/refresh tokens and scope list.
2. If an active account exists, its tokens, expiry, and scopes are merged/updated (scopes union) when they change or expand.
3. Failures to create or update the account are logged (warnings) but do not fail the OAuth callback (user still receives JWT).

Prerequisites:
* The application must have initialized `ytAccountRepo` (MSSQL-backed or in-memory fallback).
* Unified OAuth must be feature-flagged on (`OAUTH_UNIFIED_ENABLED=true`).

Rationale:
This removes the need for a second, legacy YouTube-specific OAuth flow just to populate the multi-account store. Frontend code that previously polled `/api/youtube/account` will now see an account immediately after Google OAuth if YouTube scopes were requested.

Opt-Out:
If you prefer manual provisioning, skip wiring the YouTube repository into the unified service (use the original `NewOAuthService` constructor) or omit YouTube capabilities from the requested capability set.

Security Note:
Tokens are stored as-is in the `YouTubeAccount` record in this version. For production hardening, encrypt at rest and/or store only refresh tokens with short-lived access tokens refreshed on demand.

### Active Account Video Listing Endpoint (Experimental)
`GET /api/youtube/videos/active`

Current iteration:
1. Requires JWT auth like other protected routes.
2. Resolves the caller's active `YouTubeAccount`; returns 404 if none.
3. Forces a live fetch (internally appends `source=youtube`) and delegates to the existing video listing logic.
4. Still uses the shared YouTube API client tokens (per-user token swap forthcoming).

Planned enhancements:
- Construct a per-request YouTube client from the active account's access/refresh tokens.
- Refresh tokens transparently when near expiry and persist updated expiry.
- Channel auto-discovery + backfill of `channel_id` / `channel_title` if missing.
- Cache namespace by `(user_id, channel_id)` to avoid cross-user cache leakage.

Example:
```
curl -H "Authorization: Bearer <jwt>" https://localhost:10001/api/youtube/videos/active
```
Response mirrors `/api/youtube/videos?source=youtube` shape.


## Quick Usage Flow (Google)
1. Client requests `/oauth/url?provider=google&capabilities=profile_basic`.
2. Service returns signed state + provider auth URL.
3. Browser redirects user to consent; provider calls back with `code` + `state`.
4. `/oauth/callback` verifies state, exchanges tokens, persists linkage, returns JSON containing `jwt`, `user_id`, capability list.

## Troubleshooting
| Symptom | Likely Cause | Action |
|---------|--------------|--------|
| `provider mismatch in state` | Tampered or incorrect provider param | Ensure callback routed with original provider value |
| `empty_auth_result` | Adapter failed to populate `ProviderUserID` | Inspect adapter token/userinfo logic |
| `user_create_failed` | Persistence error on new user | Check DB connectivity / constraints |
| Missing capabilities | Adapter `MapScopesToCapabilities` incomplete | Update mapping function |

## Metrics & Instrumentation (Recommended)
Add structured logging and counters:
- State verification failures
- New user creations vs re-links
- Token persistence failures
- Capability distribution

(Instrumentation not yet included to keep initial diff small.)

---
Maintainer Notes: Keep this document updated when adding providers, expanding capabilities, or modifying the linking algorithm.

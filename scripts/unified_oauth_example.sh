#!/usr/bin/env bash
set -euo pipefail
BASE_URL="${BASE_URL:-https://localhost:10001}"

cat <<'EOF'
Unified OAuth quick demo
Steps:
 1. Ensure server started with OAUTH_UNIFIED_ENABLED=true and valid GOOGLE_CLIENT_ID/SECRET + OAUTH_REDIRECT_BASE.
 2. Run this script: it will list providers then request an auth URL.
 3. Open the returned auth URL in a browser, complete consent, observe redirect.
EOF

echo "\n== Providers =="
curl -sk "${BASE_URL}/auth/oauth/providers" | jq . || curl -sk "${BASE_URL}/auth/oauth/providers"

echo "\n== Generate Auth URL (google profile_basic + youtube scopes) =="
read -r -d '' BODY <<'JSON'
{
  "provider": "google",
  "capabilities": ["profile_basic", "youtube_read", "youtube_upload"],
  "redirect_after": "https://localhost:4201/oauth/callback",
  "prompt": "consent"
}
JSON

echo "$BODY" | curl -sk -H 'Content-Type: application/json' \
  -d @- "${BASE_URL}/auth/oauth/url" | jq . || true

cat <<'EOF'
Note: If you see google_not_configured, ensure GOOGLE_CLIENT_ID/SECRET and OAUTH_REDIRECT_BASE are set and match authorized redirect URIs in Google Cloud Console.
EOF

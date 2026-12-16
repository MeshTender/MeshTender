# Building an integration

An integration is an app outside MeshTender that an organization's admins can
connect to their organization. Once connected, it can read some of that
organization's information through MeshTender's API. MeshCoord was the first.

Access works like most "Sign in with…" buttons: standard OAuth 2.0, the
authorization code grant with PKCE ([RFC 6749 §4.1][rfc6749-41],
[RFC 7636][rfc7636]), with MeshTender as the authorization server. An org admin
approves your app for one organization they run, and your app gets a token that
works for that organization only. One token per organization: an app used by
three organizations holds three tokens.

This page uses `meshtender.com`'s hosts in its examples. Your integration's page
in MeshTender lists the exact URLs for the instance you're registered on, with
Copy buttons.

| Host | What's there |
| --- | --- |
| `auth.meshtender.com` | Your account, where you register and manage integrations |
| `app.meshtender.com` | The product, including the consent screen at `/oauth/authorize` |
| `api.meshtender.com` | Everything your server calls: `/oauth/token`, `/oauth/revoke`, and the API under `/v1` |

The API host answers only in JSON, never sets cookies, and marks every response
`Cache-Control: no-store`.

## 1. Get access

Registering integrations takes the **Build integrations** capability on your
MeshTender account. Ask a MeshTender site admin for it; they grant it on the
Users page in the admin area. It lets you register and manage your own
integrations from your account settings, and nothing else. In particular, it
doesn't open the admin area.

## 2. Register your integration

Once you have the capability, your account page has an **Integrations** card,
linking to `/account/integrations` on the auth host. Register your app there.
You can have up to 10.

| Field | Notes |
| --- | --- |
| Name | Up to 80 characters. Shown to org admins on the consent screen. |
| Description | Up to 500 characters. Also on the consent screen. Say what the app does and who runs it: org admins outside your own organization won't know you, and MeshTender never shows them who registered it. |
| Homepage | Optional. Linked from the consent screen and from the organization's pages. |
| Connect URL | Where MeshTender sends an org admin who clicks **Connect** (step 4). |
| Redirect URIs | One to five. MeshTender sends authorization codes only to an exact match of one of these. |

Every URL must be `https`, except `http://localhost` and loopback addresses
(`127.0.0.1`, `[::1]`) for development. URLs can't contain a fragment (`#…`) or
a username and password, and are limited to 2,000 characters.

Your integration gets a **client ID** straight away. Then:

- **Generate a client secret** on the integration's page. It's shown once, right
  there, and never again: MeshTender keeps only a hash of it. Store it on your
  server, never in a browser or a mobile app. If you lose it, generate a new one.
  The old one stops working immediately, so update your server at the same time.
- **Ask a MeshTender site admin to approve it.** Until then it says *Waiting for
  approval*, and no organization can connect it. Approving is where the site
  admin decides what your app may ask for (its allowed scopes, see
  [Scopes](#scopes)).

You can edit the details at any time. Changes take effect immediately, without
another approval, and MeshTender logs changes to the redirect URIs. A site admin
can **disable** an integration: every organization's token stops working until
it's approved again, at which point the existing tokens work again.

## 3. The flow

```
 Org admin         MeshTender (app host)         Your app           MeshTender (API host)
     │  Settings › Integrations › Connect                │                      │
     │ ─────────────────────────────▶ 303 to Connect URL ─▶                      │
     │                                      your sign-in, then                   │
     │ ◀──────────────── 302 to /oauth/authorize?… ──────│                      │
     │  consent screen: pick an organization, Connect    │                      │
     │ ─────────▶ 303 to redirect_uri?code=…&state=… ───▶│                      │
     │                                                   │ POST /oauth/token ──▶│
     │                                                   │◀── token + org ──────│
     │ ◀── 302 to /orgs/{slug}/settings/integrations?integration={client_id} ──│
```

### Step 1: Connect

Org admins find approved integrations in their organization's **Settings ›
Integrations**. Clicking **Connect** sends them to your Connect URL with no
parameters. MeshTender remembers which organization they started from, so the
consent screen has it already chosen.

Your Connect URL should sign the person in to your own app, if they aren't
already, and then start the authorization request. People can also start the
flow from inside your app; the consent screen then asks them to choose the
organization.

### Step 2: The authorization request

Make a PKCE code verifier: 43 to 128 characters from `A-Z a-z 0-9 - . _ ~`,
generated from a secure random source. Keep it with the `state` for this
attempt, for example in your session. The code challenge is the unpadded
base64url encoding of the verifier's SHA-256 hash:

```
code_challenge = BASE64URL-NOPAD(SHA256(ASCII(code_verifier)))
```

Then send the admin's browser to the consent screen:

```
GET https://app.meshtender.com/oauth/authorize
    ?response_type=code
    &client_id=YKBkgGfUlsYu
    &redirect_uri=https%3A%2F%2Fmeshcoord.example%2Foauth%2Fcallback
    &scope=org.repeaters%3Aread
    &state=af0ifjsldkj
    &code_challenge=E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM
    &code_challenge_method=S256
```

| Parameter | Required | Notes |
| --- | --- | --- |
| `response_type` | Yes | Always `code`. |
| `client_id` | Yes | Your client ID. |
| `redirect_uri` | Yes | Exactly one of your registered redirect URIs. |
| `scope` | Yes | Space-separated scopes, each one your integration is allowed. |
| `state` | Yes | An unguessable value you check when the admin comes back, against CSRF. |
| `code_challenge` | Yes | The S256 challenge above. |
| `code_challenge_method` | Yes | Always `S256`. `plain` isn't accepted. |

Don't repeat a parameter. If the admin isn't signed in to MeshTender, they sign
in first and come back to the consent screen.

The consent screen shows your integration's name, description and homepage, and
what each scope lets it do. The admin chooses one of the organizations they're
an admin of, and clicks **Connect** or **Cancel**.

### Step 3: Back at your redirect URI

MeshTender redirects to your redirect URI, keeping any query it already has:

| Outcome | Query parameters |
| --- | --- |
| The admin connected it | `code`, `state` |
| The admin cancelled | `error=access_denied`, `state` |
| Something was wrong with the request | `error`, `error_description`, `state` |

Check `state` matches what you sent before doing anything else. The errors
returned this way are:

| `error` | Meaning |
| --- | --- |
| `unsupported_response_type` | `response_type` wasn't `code`. |
| `invalid_request` | `state` or the PKCE parameters were missing or wrong, `code_challenge_method` wasn't `S256`, or a parameter was repeated. |
| `invalid_scope` | `scope` was empty, named an unknown scope, or named one your integration isn't allowed. |
| `access_denied` | The admin clicked Cancel. |

Some problems are never redirected, because MeshTender can't trust where it would
be sending the admin: an unknown `client_id`, a `redirect_uri` that isn't an
exact match for a registered one, or an integration that's waiting for approval
or disabled. MeshTender shows the admin an error page instead.

### Step 4: Redeem the code

The code works once, and only for 60 seconds, so redeem it straight from your
callback. Authenticate with HTTP Basic auth: your client ID as the username and
your secret as the password, each form-encoded first ([RFC 6749
§2.3.1][rfc6749-231]). Client IDs and secrets use only characters that encoding
leaves alone, so in practice they go in as they are.

```
POST https://api.meshtender.com/oauth/token
Authorization: Basic base64(client_id:client_secret)
Content-Type: application/x-www-form-urlencoded

grant_type=authorization_code
&code=…
&redirect_uri=https%3A%2F%2Fmeshcoord.example%2Foauth%2Fcallback
&code_verifier=dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk
```

`redirect_uri` must be the same one the authorization request used.

A successful response:

```json
{
  "access_token": "…",
  "token_type": "Bearer",
  "scope": "org.repeaters:read",
  "org": {
    "id": "NH3lb1po89hU",
    "slug": "radio-club",
    "name": "Radio Club"
  }
}
```

- `org.id` is how your integration should recognize the organization. It's
  random, it's specific to your integration (another integration gets a different
  ID for the same organization), and it never changes: not when the organization
  is renamed, and not when it disconnects and connects again. The **slug** is the
  organization's address in MeshTender URLs, and its admins can change it.
- The token doesn't expire, and there are no refresh tokens. It works until
  someone disconnects it (see [Disconnecting](#disconnecting)). Store it like a
  password.
- Connecting an organization that's already connected issues a new token and
  ends the old one.

Errors are JSON, `{"error": "…", "error_description": "…"}`, with
`Cache-Control: no-store`:

| Status | `error` | Meaning |
| --- | --- | --- |
| 401 | `invalid_client` | No Basic auth, an unknown client, a wrong secret, or an integration that isn't approved. The response has a `WWW-Authenticate: Basic` header. |
| 400 | `unsupported_grant_type` | `grant_type` wasn't `authorization_code`. |
| 400 | `invalid_request` | `code`, `redirect_uri` or `code_verifier` was missing. |
| 400 | `invalid_grant` | The code is unknown, expired or already used, was issued to another client, or the redirect URI or verifier doesn't match. Also when the admin stopped being an admin of the organization before you redeemed it. |

A code is used up by any attempt to redeem it, successful or not, so a wrong
verifier can't be retried. Start the flow again.

### Step 5: Send the admin back

When you're done, you can send the admin back to the organization's settings,
where MeshTender confirms the integration is connected:

```
https://app.meshtender.com/orgs/{org.slug}/settings/integrations?integration={client_id}
```

## Scopes

| Scope | What it lets your integration do |
| --- | --- |
| `org.repeaters:read` | See the organization's repeaters: their names, public keys, and links to their pages in MeshTender, including pages only members can open. |

A site admin chooses which scopes your integration may ask for when they approve
it. The consent screen shows the admin these descriptions.

## API

Call the API with the organization's token:

```
GET https://api.meshtender.com/v1/org/repeaters
Authorization: Bearer …
```

### `GET /v1/org/repeaters`

Scope: `org.repeaters:read`.

Lists the organization's repeaters: every repeater owned by one of its members,
except those whose owners opted them out of the organization.

```json
{
  "repeaters": [
    {
      "id": "Hk3Pz9QaLm2T",
      "public_key": "a1b2…",
      "name": "Hilltop",
      "app_url": "https://app.meshtender.com/repeaters/Hk3Pz9QaLm2T"
    },
    {
      "id": "b7XwR4nVq0Ej",
      "public_key": "c3d4…",
      "name": "Water Tower",
      "app_url": "https://app.meshtender.com/repeaters/b7XwR4nVq0Ej",
      "public_url": "https://meshtender.com/r/b7XwR4nVq0Ej"
    }
  ],
  "next_cursor": "b7XwR4nVq0Ej"
}
```

| Field | Notes |
| --- | --- |
| `id` | The repeater's ID in MeshTender URLs. Stable, including through renames. |
| `public_key` | The repeater's MeshCore public key, as hex. |
| `name` | The repeater's name in MeshTender. |
| `app_url` | The repeater's page in MeshTender. Only people with access to the repeater can open it, such as the organization's members, so link to it for them, not for the public. |
| `public_url` | The repeater's public page. Present only when its owner published one. |

Repeaters come 100 to a page, ordered by `id`. When there are more,
`next_cursor` is set: pass it back as `?cursor=` for the next page. When it's
absent, you have them all.

### Errors and limits

Errors are JSON, `{"error": "…", "error_description": "…"}`.

| Status | `error` | Meaning |
| --- | --- | --- |
| 401 | `unauthorized` | No bearer token. |
| 401 | `invalid_token` | The token is unknown or was disconnected, or the integration is disabled. |
| 403 | `insufficient_scope` | The token wasn't granted the scope this endpoint needs. |
| 429 | `rate_limited` | Too many requests for this organization. Wait the number of seconds in `Retry-After`. |
| 404 | `not_found` | No such endpoint. |

401 and 403 responses carry a `WWW-Authenticate: Bearer` challenge ([RFC 6750
§3][rfc6750-3]).

Requests are limited twice:

- **Per organization:** bursts of up to 60 requests, then one a second.
- **Per IP address, across every organization:** bursts of up to 120, then four
  a second.

The token and revocation endpoints allow bursts of 20 per IP address, then one
every three seconds. A real integration makes one call per connection, so it
won't come close.

## Disconnecting

Either side can end an organization's connection:

- **Your integration** can revoke a token itself ([RFC 7009][rfc7009]), for
  example when an organization stops using your app:

  ```
  POST https://api.meshtender.com/oauth/revoke
  Authorization: Basic base64(client_id:client_secret)
  Content-Type: application/x-www-form-urlencoded

  token=…
  ```

  The answer is `200` whether or not the token was live, so it can't be used to
  test tokens. Only `400 invalid_request` (no `token`) and `401 invalid_client`
  are errors. A disabled integration can still revoke its tokens.

- **Any of the organization's admins** can click **Disconnect** in Settings ›
  Integrations.

- **A MeshTender site admin** can disable your integration, which stops every
  organization's token until it's approved again.

Either way, the token stops working at once and the API answers `401
invalid_token`. Reconnecting the organization starts the flow over and issues a
new token, with the same `org.id`.

## What organizations' members see

Members find every integration their organization has connected, with its
homepage and what it can see, in their organization's **Guide › Our
integrations**. MeshTender's [privacy policy](https://meshtender.com/privacy)
tells them what connected integrations receive. It doesn't name who built an
integration, so make sure your homepage says who runs it.

[rfc6749-41]: https://www.rfc-editor.org/rfc/rfc6749#section-4.1
[rfc6749-231]: https://www.rfc-editor.org/rfc/rfc6749#section-2.3.1
[rfc6750-3]: https://www.rfc-editor.org/rfc/rfc6750#section-3
[rfc7009]: https://www.rfc-editor.org/rfc/rfc7009
[rfc7636]: https://www.rfc-editor.org/rfc/rfc7636

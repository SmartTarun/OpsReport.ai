# Sign-in, roles and FDE teams

Ops-release.ai signs people in with your company's identity provider and
decides what each person may do with role-based access control (RBAC). Both
are part of the open core and cost nothing to run: no paid identity service is
needed, and the whole thing can be tried against a Keycloak container on a
laptop.

## Single sign-on (OpenID Connect)

Any standard OpenID Connect provider works: Microsoft Entra ID, Okta, Google
Workspace, Auth0, Keycloak, Dex. The server uses the authorization code flow
with PKCE, and checks the ID token's signature against the provider's
published keys (RS256/384/512 or ES256/384; never `none` or shared-secret
tokens), its issuer, audience, expiry and nonce.

Register a web application with the provider, with the redirect URL
`<OPRELEASE_BASE_URL>/auth/oidc/callback`, and set:

| Setting | Meaning |
| --- | --- |
| `OPRELEASE_OIDC_ISSUER` | The issuer URL, e.g. `https://login.microsoftonline.com/<tenant>/v2.0` |
| `OPRELEASE_OIDC_CLIENT_ID` | The application (client) id |
| `OPRELEASE_OIDC_CLIENT_SECRET` | Its secret (or `OPRELEASE_OIDC_CLIENT_SECRET_FILE`); empty for a public client |
| `OPRELEASE_OIDC_NAME` | Shown on the button, e.g. `Microsoft`, `Okta` (default "your company account") |
| `OPRELEASE_OIDC_SCOPES` | Default `openid profile email`; add `groups` where the provider needs it (Okta) |
| `OPRELEASE_OIDC_LOGIN_CLAIM` | The claim used as the login, default `preferred_username`, then `email` |
| `OPRELEASE_OIDC_GROUPS_CLAIM` | The claim listing groups, default `groups` |
| `OPRELEASE_OIDC_ALLOWED_GROUPS` | Groups whose members may sign in (comma-separated) |
| `OPRELEASE_OIDC_ALLOW_ALL` | `true` to let in everyone the provider signs in |

Besides those groups, anyone in `OPRELEASE_ALLOWED_LOGINS` and anyone given a
role on the Admin page may sign in. GitHub sign-in (and the local demo login)
stays available as "Or sign in with GitHub" when `GITHUB_CLIENT_ID` is set.

Entra ID sends group object ids unless the app registration is set to emit
group names (or app roles); map whatever it sends.

## Roles

| Role | May |
| --- | --- |
| Organisation admin | Everything, in every team: server settings, teams, roles |
| Team admin | Run one team: give its people roles, choose its engagements and repositories |
| Delivery lead | Engagements, code, promotions, approvals and rollbacks |
| FDE | Engagements, code and promotions; not approvals or rollbacks |
| Approver | Approve releases, usually for one environment; read the delivery record |
| Viewer | Read everything in scope, change nothing |
| Customer sponsor | Read their engagements, ask the assistant, give sign-offs |

A role is given to a login or to a group from the identity provider
(`group:<name>`), and limited to a team, an engagement and/or an environment.
An environment limits release actions only: "Approver for prod" approves prod
and nothing else. A customer role always names its engagement.

The release rules still apply on top: nobody approves their own release, and
an environment's approval count and approver list (`OPRELEASE_APPROVERS`) are
unchanged.

## FDE teams

An organisation admin creates a team for each group of engineers, gives it a
team admin, and assigns it engagements and repositories (each belongs to one
team at most). Team roles cover only that team's work: an FDE in "Payments"
does not see Retail's engagements. A team admin manages roles and work inside
their own team, and cannot give organisation-wide roles or take another
team's engagements. An engagement a team member creates joins their team.

Pages: **Admin > Teams and roles** (organisation admin: every team, the
organisation roles and the change log) and each team's page (its admin: its
people, roles, engagements and repositories). Every change is written to a
hash-chained audit log in `<data>/rbac/audit.jsonl`.

## Server settings

| Setting | Meaning |
| --- | --- |
| `OPRELEASE_ADMINS` | Logins made organisation admin on start |
| `OPRELEASE_CUSTOMERS` | Logins made customer sponsors on start |
| `OPRELEASE_APPROVERS` | `qa=a,b;prod=c,d`: approvers per environment (at least as many people as the environment's approval count, or the server will not start) |
| `OPRELEASE_GROUP_ROLES` | `platform-admins=admin;change-board=approver@prod`: roles for identity-provider groups |
| `OPRELEASE_DEFAULT_ROLE` | Role of someone signed in with no role: default `delivery-lead` (as before roles existed); `none` to require a role |

These only add roles; roles given on the Admin page are kept across restarts.
Until anyone is organisation admin, the delivery team may set roles up, so a
new server is never locked out.

## Enterprise

Custom roles (any set of actions, glob scopes such as `prod-*`, and deny rules
such as "contractors never touch prod") are in `enterprise/rbac` and plug into
the core through `rbac.Extension`. Isolation between separate organisations
is `enterprise/tenancy`.

## Trying it locally with Keycloak

```sh
docker run -d --name keycloak -p 127.0.0.1:8095:8080 \
  -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=<choose one> \
  quay.io/keycloak/keycloak:26.4 start-dev
```

Create a realm, a confidential client with redirect
`http://localhost:8080/auth/oidc/callback`, a "Group Membership" mapper named
`groups` (full path off), groups and users. Then start the server with
`OPRELEASE_OIDC_ISSUER=http://127.0.0.1:8095/realms/<realm>` and the client's
id and secret.

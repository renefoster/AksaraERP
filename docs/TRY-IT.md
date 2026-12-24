# Try it by hand

Three checks with a real authenticator app: two-factor login, private employee data, employment contracts. Together about 20 minutes. Use made-up data only.

Do them in order, in one terminal: later steps use variables set earlier. Each request prints its HTTP status and the answer; compare it with **Expect**.

## With the test page

The same three tests by clicking instead of `curl`. Development only; use made-up data.

Terminal 1 as in [Prepare](#prepare). Terminal 2, from the repository:

```sh
cd backend && go run ./dev/testpage
```

Open http://127.0.0.1:8090 and log in as `coba@example.com`. Then follow the steps and **Expect** results below; the page's request log shows each status and answer. If the API is not on port 8080, add `-api-port`.

## Prepare

Terminal 1, from the repository. Skip `serve` if it already runs.

```sh
podman-compose up -d
cd backend
set -a; . ./.env; set +a
go run ./cmd/erp migrate
go run ./cmd/erp create-tenant -slug coba -name "Coba" -owner-email coba@example.com -owner-name "Coba"
go run ./cmd/erp serve
```

`create-tenant` prints a password once; keep it for the next step. This is a separate trial tenant, so other logins stay untouched.

Terminal 2, any folder. Needs `curl` and `jq`.

```bash
B=http://127.0.0.1:8080
EMAIL=coba@example.com
read -rsp "Password: " PW; echo
login() { curl -sS "$B/v1/auth/login" -d "$(jq -n --arg e "$EMAIL" --arg p "$PW" --arg c "$1" '{email: $e, password: $p} + if $c == "" then {} else {code: $c} end')"; }
api() {
  local out
  out=$(curl -sS -w '\n%{http_code}' -X "$1" "$B/v1$2" -H "Authorization: Bearer $TOK" -H "X-Tenant-ID: $TID" ${3:+-d "$3"} ${4:+-H "If-Match: $4"})
  echo "HTTP ${out##*$'\n'}" >&2
  printf '%s' "${out%$'\n'*}" | jq .
}
TOK=$(login "" | jq -r .token)
TID=$(api GET /me/tenants | jq -r '.data[0].id')
CID=$(api GET /companies | jq -r '.data[0].id')
echo "tenant $TID, company $CID"
```

**Expect:** twice `HTTP 200`, then two ids, not `null`.

## Test 1: two-factor login

An authenticator code works once. When a step asks for a code, wait until the app shows a **new** one. Five wrong passwords or codes lock the account for a while.

**1.1 Start it.**

```bash
api POST /me/mfa "$(jq -n --arg p "$PW" '{password: $p}')" | jq -r .secret
```

**Expect:** `HTTP 200` and a secret. In the app (Google Authenticator, Aegis, 1Password, ...) choose "enter a setup key", name `AksaraERP`, paste the secret, type "time-based".

**1.2 Confirm it.**

```bash
read -rp "Code: " CODE
api POST /me/mfa/confirm "{\"code\": \"$CODE\"}"
api GET /me | jq .mfa
```

**Expect:** `HTTP 204`, then `HTTP 200` and `true`.

**1.3 The password alone is not enough.**

```bash
login "" | jq -c .error.code
```

**Expect:** `"mfa_required"`.

**1.4 The code you just used is refused.** Run this right after 1.3.

```bash
login "$CODE" | jq -c .error.code
```

**Expect:** `"unauthorized"`.

**1.5 A new code works.** Wait for the next code in the app.

```bash
read -rp "New code: " CODE
NEW=$(login "$CODE" | jq -r .token)
[ "$NEW" != null ] && TOK=$NEW && echo "logged in"
```

**Expect:** `logged in`. If not, wait for the next code and repeat.

## Test 2: private employee data

**2.1 Create an employee and their private data.**

```bash
BR=$(api POST "/companies/$CID/branches" '{"code": "JKT", "name": "Jakarta"}' | jq -r .id)
EMP=$(api POST "/companies/$CID/employees" "{\"name\": \"Ani\", \"position\": \"Cashier\", \"branch_id\": \"$BR\"}" | jq -r .id)
api POST "/companies/$CID/employees/$EMP/private" '{"id_number": "3171-0000 0000 0001", "bank_account": "BCA 000111"}'
```

**Expect:** three times `HTTP 201`; the last answer shows both values as typed.

**2.2 The normal employee record does not show them.**

```bash
api GET "/companies/$CID/employees/$EMP"
```

**Expect:** `HTTP 200`, without `id_number` and `bank_account`.

**2.3 The same ID number is refused, also when typed differently.**

```bash
EMP2=$(api POST "/companies/$CID/employees" "{\"name\": \"Budi\", \"position\": \"Driver\", \"branch_id\": \"$BR\"}" | jq -r .id)
api POST "/companies/$CID/employees/$EMP2/private" '{"id_number": "3171000000000001"}'
```

**Expect:** `HTTP 201`, then `HTTP 409` with code `duplicate` and `fields.id_number`. It does not name Ani.

**2.4 A person reads their own data.** This links your login to Ani.

```bash
api GET "/my/employees/$EMP/private"
ME=$(api GET /access | jq -r .member_id)
SEEN=$(api GET "/companies/$CID/employees/$EMP" | jq -r .updated_at)
api PATCH "/companies/$CID/employees/$EMP" "{\"member_id\": \"$ME\"}" "$SEEN"
api GET "/my/employees/$EMP/private"
```

**Expect:** first `HTTP 404`; after linking, `HTTP 200` with Ani's values.

**2.5 The audit log hides the values.**

```bash
api GET "/audit-log?entity=sensitive.employee_private" | jq '.data[] | {action, after}'
```

**Expect:** `HTTP 200`; the entry names the fields, but shows neither number.

**2.6 Without two-factor login it closes.** Wait for a new code in the app.

```bash
read -rp "New code: " CODE
api POST /me/mfa/disable "$(jq -n --arg p "$PW" --arg c "$CODE" '{password: $p, code: $c}')"
api GET "/companies/$CID/employees/$EMP/private"
api GET "/my/employees/$EMP/private"
```

**Expect:** `HTTP 204`, then twice `HTTP 403` with code `mfa_required`.

## Test 3: employment contracts

These do not need two-factor login.

**3.1 The longest first term the law allows: two years.**

```bash
C="/companies/$CID/employment-contracts"
K1=$(api POST "$C" "{\"employee_id\": \"$EMP\", \"kind\": \"fixed_term\", \"start_date\": \"2027-01-01\", \"end_date\": \"2028-12-31\"}" | tee /dev/stderr | jq -r .id)
```

**Expect:** `HTTP 201`, `warnings` empty.

**3.2 One day longer gives a warning, not a refusal.**

```bash
api POST "$C" "{\"employee_id\": \"$EMP2\", \"kind\": \"fixed_term\", \"start_date\": \"2027-01-01\", \"end_date\": \"2029-01-01\"}" | jq .warnings
```

**Expect:** `HTTP 201` and `term_too_long`.

**3.3 Overlapping contracts are refused.**

```bash
api POST "$C" "{\"employee_id\": \"$EMP\", \"kind\": \"permanent\", \"start_date\": \"2028-06-01\"}"
```

**Expect:** `HTTP 409`, code `overlap`.

**3.4 Extend it by one year.**

```bash
api POST "$C" "{\"employee_id\": \"$EMP\", \"kind\": \"fixed_term\", \"start_date\": \"2029-01-01\", \"end_date\": \"2029-12-31\", \"extends_id\": \"$K1\"}" | jq '{extends_id, warnings}'
```

**Expect:** `HTTP 201`, `warnings` empty.

**3.5 Which contracts need a decision?**

```bash
api GET "$C?ending_before=2030-01-01" | jq '.data[] | {employee_id, start_date, end_date}'
```

**Expect:** two contracts: Budi's, and Ani's extension. Ani's first contract is missing, because it was extended.

## When something goes wrong

- **Every code is refused:** the clock of the phone or the computer is off. Set both to automatic time.
- **Codes are refused after several tries:** the account is locked. Wait 15 minutes.
- **Phone lost:** from `backend/` with `.env` loaded, `go run ./cmd/erp reset-mfa -email coba@example.com`.
- **HTTP 429:** more than 20 logins in a minute. Wait a minute.
- **"slug" or "email" already exists:** use another slug and email in Prepare.

To finish: `go run ./cmd/erp suspend-tenant -slug coba` closes the trial tenant. Remove the entry from the authenticator app.

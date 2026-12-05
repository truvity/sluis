# Reconcile a GitHub organisation's settings

Let the GitHub controller keep an organisation's Actions variables, secrets and code security configurations from its own document.

## Before you start

- Give the organisation's App write access to organisation Administration, Secrets and Variables. Name it in `controllers.github.appRefs` ([connect a GitHub organisation](connect/github-organisation.md)).

- To switch an organisation already connected with an App of its own, install the declared App in it: the controller moves to it on its next pass. Until then `app_note` in the report says what is missing. The old App is shown as no longer used, not removed.

- Allow the controller's role `sts:AssumeRole` on the read role of step 1.

- Start in `report` mode. A setting GitHub holds that matches the document is adopted, so delete nothing first.

## 1. Create the read role in the organisation's account

The role trusts only the controller's role, optionally with an external id, and reads the document and the secrets' parameters. Each organisation has its own role.

```json
{"Effect": "Allow", "Action": "ssm:GetParameter", "Resource": [
  "arn:aws:ssm:eu-west-1:111122223333:parameter/example/sluis/github-org",
  "arn:aws:ssm:eu-west-1:111122223333:parameter/example/sluis/credentials/*"]}
```

```json
{"Effect": "Allow", "Principal": {"AWS": "<the controller's role>"}, "Action": "sts:AssumeRole",
 "Condition": {"StringEquals": {"sts:ExternalId": "example-id"}}}
```

## 2. Write the document

Store it as the parameter `/example/sluis/github-org`. It is the `org` section of a [company fragment](../../reference/sluis/policy-fragment.md). A secret names its parameter and never holds a value.

```yaml
org:
  variables:
    EXAMPLE_REGION: {value: eu-west-1, visibility: all}
  secrets:
    EXAMPLE_DEPLOY_KEY: {parameter: /example/sluis/credentials/deploy-key, visibility: private, adopt: overwrite}
  security_configurations:
    baseline:
      description: Scanning on for every repository.
      settings: {secret_scanning: enabled}
      attach: {scope: all, default_for_new_repos: all}
```

`scope: all` skips archived repositories. `default_for_new_repos` (`all`, `public`, `private_and_internal`, `none`) sets the default for new ones; left out, it is not touched.

`adopt: overwrite` writes the parameter's value once over a secret GitHub already holds. Without it, that secret stays held.

## 3. Declare the organisation

The installation lists the platform's variable names and sets their values. The organisation's document may not declare them.

```yaml
controllers:
  github:
    orgSettings:
      example-org:
        read: {roleArn: "arn:aws:iam::111122223333:role/sluis-read", region: eu-west-1, parameter: /example/sluis/github-org, externalId: example-id}
        platformVariables: ["CI_RUNNER_LABEL_*"]
        platformValued: [ACCESS_ROSTER_ISSUER]
        secretPrefix: /example/sluis/credentials/
        variables:
          CI_RUNNER_LABEL_DEFAULT: {value: self-hosted}
          ACCESS_ROSTER_ISSUER: {value: "https://sluis.example.com"}
```

## 4. Read the report

Read `settings` in the organisation's report ([GitHub organisation reference](../../reference/sluis/github-organisation.md)). `document.outcome` is `applied`, `refused` or `unreadable`. `rows` has one row for each declared setting, and the log repeats them.

| State | Meaning |
|---|---|
| `in sync` | GitHub matches the document. |
| `would adopt` | `report` mode: GitHub matches, or the secret says `adopt: overwrite`. Nothing is recorded. |
| `adopted` | `enforce` mode: the name joined the record. A variable or configuration is not written. |
| `adopt held` | GitHub holds a different value, or a secret without `adopt`. The reason names the fields. |
| `create`, `update`, `remove` | A write, or in `report` mode the write the pass would make. |
| `removal held` | The guard of step 5 held the removal. |

| Name | Meaning |
|---|---|
| `held` | The count of held rows. |
| `adopt_stale` | On a secret row: the name is recorded, so take `adopt` out. |
| `changes` | In the pass log line: writes only. |
| `roster.github_org_setting.adopted` | One [audit record](../../reference/sluis/audit-actions.md) for each adoption. |

## 5. Enforce

Add `mode: enforce` under the organisation, and the organisation to `enabledOrgs`, and roll out. The controller applies the rows and records what it wrote or adopted. Removing the organisation from `enabledOrgs` returns it to `report`.

Dropping an adopted name from the document removes it from GitHub. A pass that would remove most of the recorded names removes none, and reports `removal held`.

## Roll back

Remove `mode` and roll out. Nothing is undone, and no more is written.

Decided in: [ADR 0080](../../decisions/0080-the-github-controller-reconciles-an-organisations-settings-from-a-document-it-reads-at-run-time.md) and [ADR 0082](../../decisions/0082-the-github-controller-adopts-an-organisation-setting-it-did-not-create-on-a-match.md).

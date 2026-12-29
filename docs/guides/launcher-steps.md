# Launcher steps

This guide shows how to check a steps file before a job uses it, and how the
same steps look in a unit settings write.

For the routes that a step can call with the job token, see [Routes of a job
token](job-token-routes.md).

For the credential files that a tool step can get, see [Credential files for
tool steps](launcher-credentials.md).

A launcher step is one command that a runner starts with an argument list and
no shell. The server checks each step when it stores the step list. The command
`opendustpan job steps validate` runs the same rules on a local file, so a
person sees a bad step before the write.

## Check a steps file

A steps file holds a list of steps. Each step has a `name` and its `args`:

```json
[
  {
    "name": "init",
    "args": ["tofu", "init", "-input=false"]
  },
  {
    "name": "plan",
    "args": ["tofu", "plan", "-out", "plan.bin"]
  }
]
```

Run the check:

```sh
opendustpan job steps validate steps.json
```

The command makes no server call. On a good file it prints the step count and
exits 0. On a bad file it prints one error for each bad step, with the code
`launcher.step-invalid`, and exits 2.

The file holds `name` and `args` only. The settings body of a unit adds the
`role` and the `phase` of each step:

```json
{
  "steps": [
    {
      "name": "init",
      "role": "tool",
      "phase": "plan",
      "args": ["tofu", "init", "-input=false"]
    },
    {
      "name": "plan",
      "role": "tool",
      "phase": "plan",
      "args": ["tofu", "plan", "-out", "plan.bin"]
    }
  ]
}
```

The steps file is not the settings body: it holds `name` and `args` only. The
command refuses a file that holds `role`, `phase` or any other field. It also
refuses a file that holds more than one JSON value. The server checks `role`
and `phase` in the settings write.

## Rules of a step

- a name has 1 to 63 characters: lowercase letters, digits and `-`, with a
  letter or a digit at each end. A name is unique in the job.
- a step has 1 to 256 arguments, and at most 131072 bytes in all.
- an argument holds no NUL byte.
- the program is a bare name, or a clean absolute path. A relative path and a
  path with `..` are refused.
- the steps list has 1 to 64 steps, and its arguments have at most 131072 bytes
  in all.

## The settings write

A client sets the steps through the settings route:

```text
PUT /api/dustpan/v1/namespaces/{namespace}/units/{unit}/settings
```

The write needs the permission `unit:define-steps`. A caller that lacks it gets
status 403. The refusal text comes from the access guard.

A step list that breaks a rule is refused with status 400 and the code
`unit-settings.invalid`, before the store changes. A job that is made with a
step list that breaks a rule is refused with `job.invalid`.

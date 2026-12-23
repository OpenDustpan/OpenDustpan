# git-source-fetch Specification

## Purpose
The server fetches one commit from a Git host over HTTPS and streams the pack to a writer.
It limits the pack size and checks the destination before it sends a credential.
The fetch ends at the pack. It does not check out files or start a job.

## Requirements

### Requirement: One fetch of one commit over smart HTTP in protocol version 2

The server SHALL get the code of a commit from a Git host with the smart HTTP transport of git in protocol version 2. It SHALL ask for the one commit with depth 1, and SHALL write the raw pack to its writer as the pack arrives, with the size and the SHA-256 of the pack. It SHALL support the object formats SHA-1 and SHA-256.

#### Scenario: A commit of a SHA-1 repository
- **WHEN** the server fetches a commit of a SHA-1 repository from a host that runs `git http-backend`
- **THEN** git indexes the pack with no error, and the pack holds the commit with each tree and blob that it reaches, and no other commit

#### Scenario: A commit of a SHA-256 repository
- **WHEN** the server fetches a commit of a SHA-256 repository
- **THEN** git indexes the pack with no error

#### Scenario: A commit that the host does not have
- **WHEN** the server asks for a commit that is not in the repository
- **THEN** the fetch fails with the error "the Git host refused the fetch" and the message of the host, with no control character

#### Scenario: An error line in place of the advertisement
- **WHEN** the host answers the first request with the line `ERR access denied`
- **THEN** the fetch fails with the error "the Git host refused the fetch: access denied"

#### Scenario: A host with no protocol version 2
- **WHEN** the host answers the first request in protocol version 0 or 1, or with the "dumb" protocol
- **THEN** the fetch fails with the error "the Git host does not support this fetch", and the server sends no second request

#### Scenario: Another object format
- **WHEN** the request names SHA-256 and the host advertises `object-format=sha1`
- **THEN** the fetch fails with the error "the Git host does not support this fetch"

### Requirement: The answer of a Git host is bounded and checked

The server SHALL hold at most one pkt-line of the answer in memory. It SHALL refuse a pkt-line length that is not four hex digits, that is 3, or that is above 65,520. It SHALL refuse an advertisement above 64 KiB or 256 lines, a section that it did not ask for, an unknown stream code, more than 1 MiB of progress text and pack packets with no pack data, data after the last packet, and a pack that does not start with the pack signature and version 2 or 3. It SHALL stop at the largest pack of the request and write no byte above it.

#### Scenario: A pack one byte above the limit
- **WHEN** the host sends a pack of the limit plus one byte
- **THEN** the fetch fails with the error "the pack is larger than the limit", and the writer holds at most the limit

#### Scenario: A pack at the limit
- **WHEN** the host sends a pack of exactly the limit
- **THEN** the fetch succeeds

#### Scenario: Progress text with no end
- **WHEN** the host sends more than 1 MiB of progress text in the packfile section
- **THEN** the fetch fails with the error "the Git host broke the git protocol"

#### Scenario: An answer that ends early
- **WHEN** the connection ends before the flush packet of the pack
- **THEN** the fetch fails with an error that the caller can retry

#### Scenario: A section that was not asked for
- **WHEN** the answer starts with the section `packfile-uris`
- **THEN** the fetch fails with the error "the Git host broke the git protocol"

#### Scenario: A host that stops to send
- **WHEN** the host sends no byte for the idle time
- **THEN** the fetch fails with the error "the Git host sent no data in the idle time"

### Requirement: A credential goes only to its host, over HTTPS, and never into text

The server SHALL send a credential only in a request over HTTPS to the host that the credential names. It SHALL follow no redirect and SHALL read no answer that came from another address than the address of its request. No error, log line or audit entry SHALL hold a credential.

#### Scenario: A redirect to another host
- **WHEN** the Git host answers the first request with a redirect to another host
- **THEN** the fetch fails with the error "the Git host answered with a redirect", and the other host gets no request with an `Authorization` header

#### Scenario: A redirect to another port of the same host
- **WHEN** the caller gives an HTTP client that follows redirects, and the Git host answers with a redirect to another port of its own host name
- **THEN** the fetch fails with the error "the Git host answered with a redirect", and the other port gets no request

#### Scenario: A repository URL that is not https
- **WHEN** the request names an `http` URL, or a URL with a `%`
- **THEN** the fetch fails before any request

#### Scenario: A credential in a format verb
- **WHEN** code prints a credential with any format verb, also `%d` or `%c`, or logs it
- **THEN** the text holds the host of the credential and not the secret

### Requirement: The Forge port gives the git address of a repository

`forge.Tokens.GitURL` SHALL return the https address of a repository of the connection for the git protocol, with no call to the Git host, and SHALL return `forge.ErrInvalid` for a repository name that is not valid.

#### Scenario: GitHub
- **WHEN** the API address of the connection is `https://api.github.com` and the repository is `acme/infra`
- **THEN** the git address is `https://github.com/acme/infra.git`

#### Scenario: GitHub Enterprise Server
- **WHEN** the API address of the connection is `https://git.example.com/api/v3`
- **THEN** the git address is `https://git.example.com/acme/infra.git`

#### Scenario: A hostile repository name
- **WHEN** the repository is `acme/../x`
- **THEN** `GitURL` returns `forge.ErrInvalid`

### Requirement: The source fetch dials only allowed addresses and audits each refusal

The Fetcher adapter SHALL check the resolved address of each connection of a fetch against the outbound address rules of the Git hosts, and SHALL follow no redirect. It SHALL ask for the token of the connection only when the address of the fetch is the git address that the Forge port gives for the repository. It SHALL write one audit entry with the kind `security` and the outcome `denied` for each fetch that the address rules or the redirect rule refuse.

#### Scenario: A name that resolves to a private address
- **WHEN** the host of the repository resolves to 10.0.0.5, 169.254.169.254, 127.0.0.1 or `::ffff:10.0.0.5`
- **THEN** no connection opens, the fetch fails with an error that the caller can retry and whose text is the text of a name that does not resolve, and the audit log holds a denied entry with the action `source:fetch`, the reason class `address-refused` and the host of the repository

#### Scenario: The address rules refuse the API address of the connection
- **WHEN** the adapter asks for the token of the repository, and the API address of the connection resolves to an address that the rules refuse
- **THEN** the fetch fails for good with a text that says that the outbound address rules refuse the API address, and the audit log holds a denied entry with the action `source:fetch`, the reason class `api-address-refused` and the host of the repository

#### Scenario: A repository URL of another host
- **WHEN** the repository of the request is an https URL whose host is not the host of the git address of the connection
- **THEN** the adapter asks for no token, and no request carries an `Authorization` header

#### Scenario: A pack above the limit
- **WHEN** the pack is above `source.MaxPack`
- **THEN** `Fetch` returns `source.ErrTooLarge`

#### Scenario: A configured limit above the source limit
- **WHEN** the configuration of the adapter sets a byte limit above `source.MaxPack`
- **THEN** `New` returns `ErrInvalid` and makes no adapter, and `Fetch` refuses such a limit with `ErrInvalid` before it opens the forge connection

#### Scenario: An unknown commit
- **WHEN** the Git host does not have the commit
- **THEN** `Fetch` returns `source.ErrFetchFailed` with the message of the host

#### Scenario: A Git host that repeats the token
- **WHEN** the Git host that got the token answers an error line that holds the token
- **THEN** `Fetch` returns `source.ErrFetchFailed`, and the error text does not hold the token

#### Scenario: A Git host that repeats the token in another part of its answer
- **WHEN** the Git host that got the token puts the token in a section name or in its object format
- **THEN** `Fetch` returns an error of the same class, and the error text and the errors that it wraps do not hold the token

#### Scenario: A caller that the adapter cannot audit
- **WHEN** the audit entry of the caller has no subject
- **THEN** `Fetch` returns an error before it opens the forge connection, and sends no request

## ADDED Requirements

### Requirement: smtp-settings-are-static

The server SHALL read the SMTP settings only from a flag, an environment variable or the configuration file, and the password only from an environment variable or a file that a `*_FILE` variable names.

#### Scenario: password in the settings API
- **WHEN** a Site administrator reads the installation settings
- **THEN** the answer says whether the password is set, and never holds its value

#### Scenario: change through the API
- **WHEN** a Site administrator sends a `PATCH` for an SMTP setting
- **THEN** the server answers 409 and changes nothing

#### Scenario: wrong setting
- **WHEN** the server starts with a relay and no sender address
- **THEN** it does not start, and the error names the missing setting and holds no value

#### Scenario: plain relay that is not allowed
- **WHEN** the server starts with `smtp.tls` equal to `none`, a relay that is not a loopback address, and `egress.allowPlainConnections` off
- **THEN** it does not start, and the error names the setting and the command that changes it

#### Scenario: plain relay that is allowed
- **WHEN** `egress.allowPlainConnections` is on and `smtp.tls` is `none`, with a user name and a password
- **THEN** the server starts and sends, and the settings API shows both values

#### Scenario: effective values
- **WHEN** a Site administrator reads the installation settings
- **THEN** the answer holds the effective value and the source of each other SMTP setting

### Requirement: tls-before-credentials

The email sender SHALL use TLS with a full certificate check before it sends a credential or a message, except on a plain connection to a loopback address or while `egress.allowPlainConnections` is on.

#### Scenario: relay without STARTTLS
- **WHEN** the mode is `starttls` and the relay does not offer it
- **THEN** the send fails, and the relay gets no credential and no message

#### Scenario: wrong certificate
- **WHEN** the certificate of the relay is expired, self-signed or for another name
- **THEN** the send fails, also when plain connections are allowed

#### Scenario: plain connection to another host
- **WHEN** the mode is `none`, the address of the open connection is not loopback and `egress.allowPlainConnections` is off
- **THEN** the send fails, and the relay gets no byte

#### Scenario: setting changes while the server runs
- **WHEN** an administrator turns `egress.allowPlainConnections` off
- **THEN** the next connection with the mode `none` to another host fails

### Requirement: no-header-injection

The email sender SHALL refuse a header value that holds CR, LF or NUL, and SHALL put no text of a user in a header.

#### Scenario: address with a second header
- **WHEN** the sender gets a recipient address with a line break and a `Bcc` header
- **THEN** it sends nothing and reports a permanent failure

#### Scenario: hostile token name
- **WHEN** the name of the token holds HTML
- **THEN** both parts of the email show the name as text

### Requirement: bounded-send

The email sender SHALL end each send at the time limit of the dispatcher and SHALL read a bounded part of each answer.

#### Scenario: relay that does not answer
- **WHEN** the relay accepts the connection and sends nothing
- **THEN** the send ends at the time limit with a temporary failure

### Requirement: no-relay-text-in-records

The server SHALL store the class of a send failure, and SHALL log the class with the relay host and the setting that refused. It SHALL NOT store or log the text of the relay.

#### Scenario: answer that repeats the address
- **WHEN** the relay refuses a message with a text that holds the address
- **THEN** no log line, delivery or audit entry holds that text

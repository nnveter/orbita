# Security of Orbita

[Русская версия](SECURITY.ru.md)

## Reporting a vulnerability

If the [Security tab](https://github.com/nnveter/orbita/security) has the **Report a vulnerability** button, send a private report with it. Otherwise, [open an issue](https://github.com/nnveter/orbita/issues/new) and request a private channel. In the public issue this request is sufficient. Send details and files only through the private channel.

In the private report specify the version of Orbita, the OS, the way of installation, the affected component, the rights required and the possible consequences. Describe the behaviour observed on test data. Remove live secrets even from a private report.

## What to leave out of reports and screenshots

- Keys of administrators, users and devices, API, GitHub and S3 tokens, authorisation headers, TOTP and recovery codes.
- Invitation links, QR codes, connection commands, installers and archives of the browser agent. They may hold a device key.
- `*.env` files, `jobs.json` and the files next to it, PostgreSQL dumps and backups from the panel. The state of Main contains the encryption key of the storage.
- Contents of user files, real addresses of nodes and personal data in logs.

If a token has become public, revoke it and check the activity log. Revoking a shared token disconnects all devices that use it. Before the administrator key is changed, save a protected copy of the current configuration and consider which stored data depends on the key.

## Boundaries of trust

The administrator of Main has access to the data of the cluster. An agent receives the data it requires for work and runs programs with the rights of its account. Tasks with secrets are provided only to devices marked as trusted, but the owner of the device and the program itself can read the values. Approval of a template permits users without the right to execute custom code to run its code. Verify who has access to devices, roles, backups and running code. Use HTTPS to connect over the internet.

[Access model and permissions](native/README.md#11-security) · [Roles](native/README.md#71-roles-and-permissions) · [Backups](native/README.md#102-backups)

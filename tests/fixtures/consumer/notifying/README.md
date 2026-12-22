# notifying consumer

Notification capture builds the recipient reference with a declared ORM identity (`orm.IdentityOf`). Inbox pages use the public ORM page aliases. The PostgreSQL test sends a captured notification, reads it from the recipient's inbox, decodes the typed payload and marks it read.

PostgreSQL cases are opt-in (`make test-postgres`).

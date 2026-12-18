## 1. Foreign key from temp_admins to principals

- [x] 1.1 Add the foreign key to the baseline of each dialect. Removal test: `TestTempAdminsRefuseAPrincipalThatDoesNotExist` fails on SQLite and PostgreSQL.
- [x] 1.2 Prove that the staged check of a SQLite backup refuses a dangling row. Removal test: `TestStagedBackupRefusesADanglingTempAdmin` fails without the foreign key.
- [x] 1.3 Correct the comment of `backup.TableTempAdmins`.

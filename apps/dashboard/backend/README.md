# Amadeus data service

NestJS and SQLite. Keeps accounts, bots, projects, automations and notes settings, and signs people in. The gateway and the desktop app talk to it on `127.0.0.1`.

```sh
npm ci
npm run start:dev      # AMADEUS_DASHBOARD_DB_PATH picks the database file
npm test
npm run test:e2e
```

Running it on a server: [deploy/docker](../../../deploy/docker/README.md).

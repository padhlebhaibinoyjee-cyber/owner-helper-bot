# Owner Helper (Telegram MTProto Bot in Go)

**Owner Helper** ek Go MTProto bot (`github.com/amarnathcjd/gogram`) hai jo Telegram **Groups**, **Supergroups**, aur **Channels** ko unke **Owner** ke through manage karta hai.

## Features
- **MTProto Engine (`gogram`)**: Persistent update stream + DC redirect retry + local session cache (`data/bot.session`).
- **Local Database (`data/chats.json`)**: Testing ke liye aapke main device par thread-safe atomic JSON file storage (zero external DB setup!).
- **Permission Check**: Bot add/promote hone par required admin rights check karta hai:
  - Groups / Supergroups: `Delete messages`, `Ban users`, `Invite users`
  - Channels: `Post messages`, `Edit messages`, `Delete messages`
  - Missing hone par warning deta hai (optional `AUTO_LEAVE_ON_NO_PERM=true` par auto-leave).
- **Logger Channel (`LOGGER_CHAT_ID`)**: Bot startup, added/promoted, missing permissions, demoted, aur kicked/banned/left events ka HTML log aapke logger channel me bhejta hai.
- **Bounded Concurrent Worker Pool (`internal/dispatcher`)**: Configurable `WORKER_COUNT` aur `QUEUE_SIZE` ke saath parallel update processing, **per-chat ordered lock** ke saath (ek slow group doosre groups ko block nahi karta).
- **`/start` & `Manage group Settings`**: Reference screenshots ke layout me `/start`, `/help`, `/reload`, `/settings` (`Open in pvt` deep link), strict **Bot Admin + User Owner** filter, pagination, aur `Refresh`.

## Setup & Run
1. `.env.example` ko `.env` naam se copy karein:
   ```powershell
   Copy-Item .env.example .env
   ```
2. `.env` me ye values fill karein:
   - `API_ID` & `API_HASH` (https://my.telegram.org se)
   - `BOT_TOKEN` (`@BotFather` se)
   - Optional: `LOGGER_CHAT_ID` (apne private logger channel/group ka ID, e.g. `-100...`; bot ko usme admin banayein)
3. Run karein:
   ```powershell
   go run ./cmd/owner-helper
   ```
   Ya build karke chalayein:
   ```powershell
   go build -o owner-helper.exe ./cmd/owner-helper
   .\owner-helper.exe
   ```

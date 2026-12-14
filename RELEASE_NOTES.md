# Tree Client 4.0.0

## What's new

- **Player and Tree House, rebuilt in Material 3 Expressive.** The skin page is three clear blocks — Skin, Cape and Apply — with icon headers and a status pill that always shows what is equipped. The 3D preview sits on a glowing stage, and the animation and model pickers are springy segmented controls. Tree House panels are grouped into titled sections, chat bubbles got expressive shapes and a springy entrance, and the message composer lifts and glows when focused.
- **Animated navigation.** One spring pill slides to the active item in the main sidebar and in Settings — every section change is a single shared motion.
- **New Updates section.** A dedicated page with your current version, the latest release, release notes and one **Check for updates** button. The old GitHub redirect button is gone.
- **Updates now check themselves at startup.** While the loading screen is up, Tree Client quietly checks for a signed release, downloads it in the background, and installs it on its own — during that same loading screen when it is fast, otherwise automatically at the next launch. No prompts, no extra clicks, and never a mid-session restart.
- **Update checks are fast again.** Resolving the latest release no longer uses the rate-limited GitHub API, so checks answer in a moment instead of waiting on quota.
- **More reliable installs.** The swap helper retries files that are still busy, relaunches the launcher on every failure path so a failed update never leaves a dead window, removes its staged files and records when done, and keeps the previous build one rename away until the new one proves it starts.

## Notes

- Instances, worlds, mods, accounts, servers and settings live outside the install folder and are never touched by an update.
- Nothing to do after updating. Everything keeps working where it was.
- If the launcher ever fails to start after an update, rename `TreeClient.exe.bak` back over `TreeClient.exe`.

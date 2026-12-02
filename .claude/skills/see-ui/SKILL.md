---
name: see-ui
description: Take screenshots of the prq dashboard in light and dark, and look at them. Use after a change that affects how the dashboard looks, or when asked to see or screenshot the UI.
---

# See the UI

1. Run `make shots`. It starts a sandbox with sample data and 90 days of history (`--seed --history`), saves the queue as `.shots/light.png` and `.shots/dark.png` and the analytics page as `.shots/analytics-light.png` and `.shots/analytics-dark.png`, and removes the sandbox. The history closes before this week, so the queue's lane counts and "done this week" match a plain `--seed` sandbox, but its median wait (a 30-day figure) includes the history.
2. To show a state the sample data does not have, start a sandbox, change it through the API, then run `scripts/shots.sh "$url"`. Remove the sandbox when done.
3. Read the PNGs for the pages you changed. Look for text that overflows or is cut off, empty lanes that should have cards, and colours that only work in one theme.
4. Report what you saw, with the file names.

Screenshots cannot show menus or hover states. For those, use the `claude-in-chrome` skill against a sandbox URL.

---
name: see-ui
description: Take screenshots of the prq dashboard at desktop and phone width, in light and dark, and look at them. Use after a change that affects how the dashboard looks, or when asked to see or screenshot the UI.
---

# See the UI

1. Run `make shots`. It starts a sandbox with sample data, takes 4 screenshots, and removes the sandbox. The sample data is backdated, so cards show ages like `2d` instead of `<1m`.
2. To show one project, add a page fragment: `scripts/shots.sh --page '#project=costwise'`.
3. To show a state the sample data does not have (an empty queue, a long title, many tags), start your own sandbox, set the state through the API, and point the script at it:
   ```bash
   scripts/sandbox.sh up --seed                 # note name= and url=
   curl -s -X POST "$url/api/prs/2/drop"        # change the state
   scripts/shots.sh --url "$url"
   scripts/sandbox.sh down "$name"
   ```
4. Read each PNG that the script prints: `.shots/desktop-light.png`, `.shots/desktop-dark.png`, `.shots/phone-light.png`, `.shots/phone-dark.png`.
5. Look for these problems:
   - text that overflows or is cut off
   - layout that breaks at phone width (390 px)
   - a lane that is empty when the data says it should have cards
   - low contrast, or a colour that only works in one theme
   - a page status that is not 200 (the script prints it)
6. Report what you saw, with the file name of each screenshot.

The screenshots show the page after it loads. They cannot show menus, hover states or keyboard focus. To check those, use the `claude-in-chrome` skill against the sandbox URL.

Screenshots differ a little between machines because fonts render differently. Do not compare pixels between environments. Look at the images.

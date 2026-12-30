# New episodes start at the first heard episode

## Why

When a user adds a show, discovery finds its older episodes. spomory shows them all as **New**. The user usually heard
these episodes before spomory recorded plays. The list must show only episodes that are useful to the user.

## Behavior

- The start point of a show is the episode with the oldest recorded play.
- An episode is new if it has no plays, is not skipped, and its number is not less than the number of the start point.
- Older episodes without plays are not in the overview, the new count, or the JSON API.
- The show page lists older episodes as "Not started". They have play buttons, but no **New** badge and no **Skip** button.
- If a show has no recorded plays, all its episodes without plays are new.
- The rule also applies to shows that exist already.

## Approaches

1. **Start at the episode heard first (selected).** spomory calculates the start point from the stored plays. A later
   play of an old episode does not move it.
2. **Start at the lowest heard episode number.** One play of an old episode makes all episodes after it new.
3. **Skip old episodes when a show is added.** This stores a guess as a user decision and does not correct existing shows.

## Limits

If the first recorded play is from an old episode, all later episodes without plays are new. The user must skip them.

There are no new settings and no new stored data.

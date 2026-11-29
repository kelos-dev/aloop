# Connect Apple Shortcuts

Send today's iPhone Calendar agenda and selected app notifications to aloop. Your iPhone chooses what to share. The same agent that handles mail and the daily digest sees the submitted summaries. Calendar events stay on the phone or in their calendar account.

## Pair your iPhone

1. Sign in to the **Signal inbox**, find **Apple Shortcuts**, and tap **Create Shortcuts token**. Copy the token before leaving the page. Both automations can use it. [Dev signal inbox](https://dev-aloop.kelos.dev/inbox#shortcuts)
2. In each shortcut, capture **Current Date** once at the start. Use **Format Date → Custom** with `yyyy-MM-dd'T'HH:mm:ss.SSSXXXXX` to keep the phone's local time and offset. Use this formatted value for the `at` field.
3. Finish each shortcut with **Get Contents of URL**. On dev the URL is `https://dev-aloop.kelos.dev/api/shortcuts/signals`. For your own deployment use the same path on your HTTPS dashboard. Choose **POST** and **Request Body → JSON**. Add a header named `Authorization` with the value `Bearer YOUR_TOKEN`. Enter the fields below as **Text** values, inserting Shortcuts variables where indicated. Shortcuts handles JSON escaping. [Apple’s HTTP request guide](https://support.apple.com/guide/shortcuts/request-your-first-api-apd58d46713f/ios)

### iPhone Calendar

1. Create a shortcut with a daily **Time of Day** trigger before aloop's digest. Dev sends the digest at 09:00 UTC. Choose the corresponding time on your phone.
2. Use **Find Calendar Events** for the calendars you want to share. Include events that overlap today (start before tomorrow and end after the start of today), sorted by start date.
3. Use **Repeat with Each** to format a line for each event using its start time and title, or “All day” and its title. **Combine Text** with new lines. If the result is empty, use “No events today”.
4. Add the POST action with `kind` set to `calendar`, `at` set to the formatted date, and `summary` set to the combined text. Run it once and grant calendar access when prompted.

A request for the morning agenda looks like this.

```json
{
  "kind": "calendar",
  "at": "2026-11-30T08:45:00.000+00:00",
  "summary": "09:30 Design review\nAll day · Book return"
}
```

You can run the shortcut again after a schedule change. The timestamp lets aloop distinguish the updated agenda from the earlier snapshot for the same local date.

### App notifications

1. On an iPhone with the **Notification** automation trigger (documented for iOS 27), select one app, for example your airline. Add a filter such as **Message contains “gate change”**. Leave aloop's own notifications out of your rules to avoid feeding its alerts back into triage. [Apple’s event triggers](https://support.apple.com/guide/shortcuts/event-triggers-apd932ff833f/10.0/ios/27)
2. Add a **Text** action with a summary of what that rule means, such as “The airline reported a gate change. Check the boarding pass.” This recipe works with a fixed summary and needs no access to Notification Center history.
3. Add the POST action with `kind` set to `notification`, `app` set to the selected app's name, `at` set to the formatted date, and `summary` set to the Text output. Run it manually to allow access to your aloop URL, then test with a matching notification.

```json
{
  "kind": "notification",
  "at": "2026-11-30T08:51:23.421+00:00",
  "app": "Airline",
  "summary": "The airline reported a gate change. Check the boarding pass."
}
```

## Verify delivery

**Get Contents of URL** returns `{"status":"accepted"}` (HTTP 202) after the signal reaches the durable inbox. Add **Show Result** while setting up. Repeating the same payload with its original timestamp counts once, including after an aloop restart. A later notification with a new timestamp counts separately. Summaries can contain up to 4096 UTF-8 bytes.

Pending signals appear under **iPhone Calendar** or **App notification** in the private **Signal inbox**. Triage can handle a signal before you open the page. The overview's received count includes handled signals, and **Notifications** shows any alert the worker chose to send. Your configured models receive the summaries sent by these shortcuts.

For HTTP 401, check the bearer header and token. To disconnect both automations, select **Revoke token** in the inbox. To pair again, create a token and update both shortcuts.

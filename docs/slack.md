# Slack setup

[← Back to the README](../README.md)

Bot mode (recommended; the only Slack mode that supports [replies](replies.md#slack-replies)):

1. Go to <https://api.slack.com/apps>, choose "Create New App", then "From an app manifest", pick your workspace and paste:

   ```yaml
   display_information:
     name: hookbell
   features:
     bot_user:
       display_name: hookbell
       always_online: false
   oauth_config:
     scopes:
       bot:
         - chat:write
         - im:write
   settings:
     org_deploy_enabled: false
     socket_mode_enabled: false   # set true, and add interactivity, for replies (see Slack replies)
     token_rotation_enabled: false
   ```

   There are no event subscriptions. For phone replies use the manifest under [Slack replies](replies.md#slack-replies) instead; it also adds the history scopes and events that typed "Other" answers need.
2. Install the app to your workspace and copy the Bot User OAuth Token (`xoxb-...`). Your workspace may require admin approval for the app.
3. Run `hookbell init`, choose Slack, paste the token. Then choose where alerts go:
   - **DM to yourself:** enter your Slack member ID (Profile, then "...", then "Copy member ID"). `init` opens the DM through `conversations.open`, which is why `im:write` is needed, and stores the resulting DM ID.
   - **A channel:** enter the channel ID (`C...`) and invite the bot to that channel first (`/invite @hookbell`).

Webhook mode (alternative): create an app with "Incoming Webhooks" enabled, add a webhook to a channel, and give `init` the URL. This is send-only and does not need a bot token or scopes. The `channel` setting is ignored.

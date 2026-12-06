# Xiaomi OH2P voice bridge

The Multica CLI connects a local Xiaomi account to the selected agent’s Chat. Run the matching Multica server and agent runtime, then sign in with a personal CLI profile that can invoke the agent. To build the CLI from the repository root, run the following command.

```sh
(cd server && go build -o bin/multica ./cmd/multica)
```

The examples below use `multica` on your PATH. For a checkout build, use `./server/bin/multica` in its place.

## Authorize Xiaomi and discover speakers

```sh
multica xiaomi login
multica xiaomi check
multica xiaomi discover --profile PROFILE
```

Open the temporary QR image indicated by the login command and scan it with your Xiaomi account app. Approve on the phone and wait for the CLI to confirm. The CLI deletes the QR image after login or cancellation and saves the session in `~/.multica/xiaomi-session.json`. To reuse an existing local Xiaomi session, pass `--mi-token "$HOME/.mi.token"` to the check, discover and listen commands.

The check command only counts compatible devices. Discovery publishes the device picker every eight seconds while another speaker service can continue listening. Press Ctrl+C to stop discovery before starting the Multica listener.

On the agent page, open **Messaging → Add messaging channel → Xiaomi OH2P speaker**, choose a speaker and set the call name. Agents sharing that speaker in a workspace need distinct call names. Anyone who speaks to the trained device can submit a question using the bridge owner’s identity. Multica checks invocation permissions for each submission and keeps the agent’s approval settings. The editable spoken instructions apply to voice submissions.

## Configure a private rule

For the call name **小禾**, use the trigger **帮我找小禾** and the reply **小禾已接通，请提问**. In the Xiaomi speaker app, open training in the skills center, restrict the rule to the selected speaker, and grant the required privacy permission there. An existing matching rule can be reused. [Xiaomi’s training instructions](https://ics-resources.xiaomi.com/ics-resources/articles/60659277b4a57cb035c2967a.html)

To inspect a rule without changing it, use the product app ID for the OH2P model. This is the XiaoAI product app ID, distinct from the individual speaker’s device ID.

```sh
multica xiaomi check --check-training '小禾' --training-product-id APP_ID
```

`configured` confirms the trigger, reply, device scope and product. `missing` means the phrase was absent from the complete list. For `manual`, inspect the rule and consent in the Xiaomi speaker app.

## Listen

```sh
multica xiaomi listen --profile PROFILE
```

When ready to switch, stop the existing speaker listener through its normal controls. Multica takes its own process lock and the original listener’s lock at the default installation path. For a custom installation, supply its lock path explicitly.

```sh
multica xiaomi listen --profile PROFILE --shared-lock /path/to/listener.lock
```

To authorize creation of missing private rules on configured devices, add the product app ID. The bridge checks consent and conflicts, then reads back a newly saved rule. It leaves existing phrases intact.

```sh
multica xiaomi listen --profile PROFILE --training-product-id APP_ID
```

The discover and listen commands also accept `--server-url ORIGIN --workspace-id UUID` with a personal access token in `MULTICA_TOKEN`. Use HTTPS or a loopback HTTP server.

Wake the speaker and say the trigger. After the trained reply, ask the first question within 20 seconds. Wake it again for a follow-up within 60 seconds of playback. Say **退出** to close the session. A new handoff opens a separate Chat and ends playback for the old turn. A public plan can be spoken while the agent works. After about 30 seconds the bridge releases playback, and later replies remain in the original Chat. Open the Chat from the channel row to read the full answer.

Console timings cover cloud question receipt, native Chat acceptance, and Xiaomi’s acceptance of a TTS request. The speaker provides no playback-complete receipt.

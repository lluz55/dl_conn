// Host half: contributes nothing on the Node host; all capability is the
// browser client half (./client), which the dsh-client-runner loads because
// this package declares `dsh.client.platform: "web"`.
export function apply() {}

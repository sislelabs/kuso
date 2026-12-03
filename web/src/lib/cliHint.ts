// Server warnings are written for the CLI and name a command. On the web
// the same change is a button: name that instead.
const SECRET_SET = /`kuso secret set [^`]*`/g;

export function webHint(msg: string, env: string): string {
  return msg.replace(SECRET_SET, `"Set in ${env}" on the service's Variables tab`);
}

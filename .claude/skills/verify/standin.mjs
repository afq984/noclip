// Stands for Claude's API, on loopback. It answers "Done: <end of what was sent>". A message with
// `@do [[NAME, INPUT], …]` makes those tool calls first, and `@slow N` answers a word a second.
// A line `@wait N` of its own holds the answer back N seconds, and leaves it as it would be.
// `asked` has the model and the effort of each request for an agent's next step, in order.
// It is also everybody's proxy, so whatever tries to leave the computer ends here.
import http from "node:http";

export function standin() {
  const asked = [];
  const server = http.createServer(async (request, response) => {
    let body = "";
    for await (const part of request) body += part;
    if (request.method !== "POST" || !/^(http:\/\/[^/]+)?\/v1\/messages($|\?)/.test(request.url)) return void response.writeHead(404).end("{}");
    const { messages, model, stream, tools, output_config } = JSON.parse(body);
    if (tools?.length) asked.push({ model, effort: output_config?.effort });
    // What was said since its last answer, without what Claude Code adds of its own.
    const since = messages.slice(messages.findLastIndex((m) => m.role === "assistant") + 1).filter((m) => m.role === "user")
      .flatMap((m) => (typeof m.content === "string" ? [{ type: "text", text: m.content }] : m.content));
    const result = since.some((b) => b.type === "tool_result");
    const said = since.filter((b) => b.type === "text" && !/^\s*<(system-reminder|command-|local-command-)/.test(b.text)).map((b) => b.text).join("\n").trim();
    const at = said.indexOf("@do [");
    const calls = at >= 0 && !result && tools?.length ? JSON.parse(said.slice(at + 4).split("\n")[0]) : [];
    const slow = Number(/@slow (\d+)/.exec(said)?.[1] ?? 0);
    const failed = since.some((b) => b.type === "tool_result" && b.is_error);
    const answer = result ? `Done: the step ${failed ? "failed" : "ran"}` : `Done: ${said.slice(-200)}`;
    const message = { id: `msg_${Date.now()}`, type: "message", role: "assistant", model, content: [], stop_reason: null, usage: { input_tokens: 1, output_tokens: 1 } };
    if (!stream) {
      response.setHeader("content-type", "application/json");
      return void response.end(JSON.stringify({ ...message, content: [{ type: "text", text: answer }], stop_reason: "end_turn" }));
    }
    const wait = Number(/^@wait (\d+)$/m.exec(said)?.[1] ?? 0);
    if (wait) await new Promise((done) => setTimeout(done, wait * 1000));
    response.writeHead(200, { "content-type": "text/event-stream" });
    const event = (type, data) => response.write(`event: ${type}\ndata: ${JSON.stringify({ type, ...data })}\n\n`);
    const block = (index, start, delta) => {
      event("content_block_start", { index, content_block: start });
      for (const d of delta) event("content_block_delta", { index, delta: d });
      event("content_block_stop", { index });
    };
    event("message_start", { message });
    calls.forEach(([name, input], i) => block(i, { type: "tool_use", id: `toolu_${Date.now()}_${i}`, name, input: {} },
      [{ type: "input_json_delta", partial_json: JSON.stringify(input) }]));
    if (!calls.length) {
      event("content_block_start", { index: 0, content_block: { type: "text", text: "" } });
      for (let i = 0; i < (slow || 1); i++) {
        event("content_block_delta", { index: 0, delta: { type: "text_delta", text: slow ? `word${i} ` : answer } });
        if (slow) await new Promise((done) => setTimeout(done, 1000));
      }
      event("content_block_stop", { index: 0 });
    }
    event("message_delta", { delta: { stop_reason: calls.length ? "tool_use" : "end_turn" }, usage: { output_tokens: 1 } });
    event("message_stop", {});
    response.end();
  });
  server.on("connect", (request, socket) => socket.end("HTTP/1.1 403 Forbidden\r\n\r\n"));
  return new Promise((done) => server.listen(0, "127.0.0.1", () => done(Object.assign(server, { asked }))));
}

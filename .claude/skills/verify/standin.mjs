// Stands for Claude's API, Codex's and Gemini's, on loopback. It answers "Done: <end of what was sent>". A message with
// `@do [[NAME, INPUT], …]` makes those tool calls first, and `@slow N` answers a word a second.
// `@fail` in a message to Gemini breaks the request off with an error.
// A line `@wait N` of its own holds the answer back N seconds, and leaves it as it would be.
// `asked` has the model and the effort of each request for an agent's next step, in order. `codex`
// has those of Codex, with what was `said`, and `cut` on one that broke off before its answer was whole.
// `agy` has those of Antigravity, without the ones for a title.
// It is also everybody's proxy, so whatever tries to leave the computer ends here.
import http from "node:http";

/** What the marks in a message ask for. */
function marks(said) {
  const at = said.indexOf("@do ["), number = (pattern) => Number(pattern.exec(said)?.[1] ?? 0);
  return { calls: at >= 0 ? JSON.parse(said.slice(at + 4).split("\n")[0]) : [], slow: number(/@slow (\d+)/), wait: number(/^@wait (\d+)$/m) };
}
const seconds = (n) => new Promise((done) => setTimeout(done, n * 1000));
const events = (response) => (type, data) => response.write(`event: ${type}\ndata: ${JSON.stringify({ type, ...data })}\n\n`);

export function standin() {
  const asked = [], codex = [], agy = [];
  const server = http.createServer(async (request, response) => {
    let body = "";
    for await (const part of request) body += part;
    if (request.method === "POST" && request.url === "/v1/responses") return void responses(JSON.parse(body), response, codex);
    if (request.method === "POST" && request.url.startsWith("/v1beta/models/")) return void gemini(JSON.parse(body), request.url, response, agy);
    if (request.method !== "POST" || !/^(http:\/\/[^/]+)?\/v1\/messages($|\?)/.test(request.url)) return void response.writeHead(404).end("{}");
    const { messages, model, stream, tools, output_config } = JSON.parse(body);
    if (tools?.length) asked.push({ model, effort: output_config?.effort });
    // What was said since its last answer, without what Claude Code adds of its own.
    const since = messages.slice(messages.findLastIndex((m) => m.role === "assistant") + 1).filter((m) => m.role === "user")
      .flatMap((m) => (typeof m.content === "string" ? [{ type: "text", text: m.content }] : m.content));
    const result = since.some((b) => b.type === "tool_result");
    const said = since.filter((b) => b.type === "text" && !/^\s*<(system-reminder|command-|local-command-)/.test(b.text)).map((b) => b.text).join("\n").trim();
    const { slow, wait, ...marked } = marks(said), calls = !result && tools?.length ? marked.calls : [];
    const failed = since.some((b) => b.type === "tool_result" && b.is_error);
    const answer = result ? `Done: the step ${failed ? "failed" : "ran"}` : `Done: ${said.slice(-200)}`;
    const message = { id: `msg_${Date.now()}`, type: "message", role: "assistant", model, content: [], stop_reason: null, usage: { input_tokens: 1, output_tokens: 1 } };
    if (!stream) {
      response.setHeader("content-type", "application/json");
      return void response.end(JSON.stringify({ ...message, content: [{ type: "text", text: answer }], stop_reason: "end_turn" }));
    }
    if (wait) await seconds(wait);
    response.writeHead(200, { "content-type": "text/event-stream" });
    const event = events(response);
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
        if (slow) await seconds(1);
      }
      event("content_block_stop", { index: 0 });
    }
    event("message_delta", { delta: { stop_reason: calls.length ? "tool_use" : "end_turn" }, usage: { output_tokens: 1 } });
    event("message_stop", {});
    response.end();
  });
  server.on("connect", (request, socket) => socket.end("HTTP/1.1 403 Forbidden\r\n\r\n"));
  return new Promise((done) => server.listen(0, "127.0.0.1", () => done(Object.assign(server, { asked, codex, agy }))));
}

let answers = 0;
/** The answer to Codex: a message, or the calls first and "Done: the step ran" after them. */
async function responses({ input, model, reasoning }, response, codex) {
  const said = (input.findLast((i) => i.type === "message" && i.role === "user")?.content ?? []).map((c) => c.text ?? "").join("\n").trim();
  // After a call's output Codex can say of its own which commands still run.
  const result = input.findLast((i) => i.role !== "developer").type.endsWith("_call_output"), { slow, wait, ...marked } = marks(said), calls = result ? [] : marked.calls;
  const ask = { model, effort: reasoning?.effort, said }, id = ++answers;
  codex.push(ask);
  response.on("close", () => { if (!response.writableEnded) ask.cut = true; });
  if (wait) await seconds(wait);
  response.writeHead(200, { "content-type": "text/event-stream" });
  const event = events(response);
  event("response.created", { response: { id: `resp${id}`, status: "in_progress" } });
  if (!calls.length) {
    const message = { id: `msg${id}`, type: "message", role: "assistant" }, words = slow ? Array.from({ length: slow }, (_, i) => `word${i} `) : [result ? "Done: the step ran" : `Done: ${said.slice(-200)}`];
    event("response.output_item.added", { output_index: 0, item: { ...message, status: "in_progress", content: [] } });
    for (const delta of words) {
      if (ask.cut) return;
      event("response.output_text.delta", { output_index: 0, content_index: 0, item_id: message.id, delta });
      if (slow) await seconds(1);
    }
    event("response.output_item.done", { output_index: 0, item: { ...message, status: "completed", content: [{ type: "output_text", text: words.join(""), annotations: [] }] } });
  }
  calls.forEach(([name, args], i) => event("response.output_item.done",
    { output_index: i, item: { id: `call${id}_${i}`, call_id: `call${id}_${i}`, type: "function_call", name, arguments: JSON.stringify(args), status: "completed" } }));
  event("response.completed", { response: { id: `resp${id}`, status: "completed", usage: { input_tokens: 1, output_tokens: 1, total_tokens: 2 } } });
  response.end();
}

/** The answer to Antigravity: a message, or the calls first and "Done: …" with what they gave after them. */
async function gemini({ contents, systemInstruction, generationConfig }, url, response, agy) {
  const parts = contents.at(-1).parts, results = parts.flatMap((p) => p.functionResponse ?? []);
  const words = parts.map((p) => p.text ?? "").join("\n");
  const said = results.length ? results.map((r) => Object.values(r.response).join("\n")).join("\n") : (/<USER_REQUEST>([^]*?)<\/USER_REQUEST>/.exec(words)?.[1] ?? words).trim();
  const titles = /conversation title generator/.test(JSON.stringify(systemInstruction ?? ""));
  if (!titles) agy.push({ model: /models\/([^:]+):/.exec(url)?.[1], effort: generationConfig?.thinkingConfig?.thinkingLevel?.toLowerCase() });
  const { slow, wait, ...marked } = titles ? marks("") : marks(said), calls = results.length ? [] : marked.calls;
  if (!titles && said.includes("@fail")) {
    response.writeHead(400, { "content-type": "application/json" });
    return void response.end(JSON.stringify({ error: { code: 400, message: "The stand-in was told to fail.", status: "INVALID_ARGUMENT" } }));
  }
  if (wait) await seconds(wait);
  const whole = (parts, finishReason) => ({ candidates: [{ content: { role: "model", parts }, finishReason, index: 0 }],
    usageMetadata: { promptTokenCount: 1, candidatesTokenCount: 1, totalTokenCount: 2 } });
  const answer = calls.length ? calls.map(([name, args]) => ({ functionCall: { name, args } })) : [{ text: titles ? "A title" : `Done: ${said.slice(-200)}` }];
  if (!url.includes(":streamGenerateContent")) {
    response.setHeader("content-type", "application/json");
    return void response.end(JSON.stringify(whole(answer, "STOP")));
  }
  response.writeHead(200, { "content-type": "text/event-stream" });
  const event = (data) => response.write(`data: ${JSON.stringify(data)}\n\n`);
  for (let i = 0; i < slow && !response.destroyed; i++) {
    event(whole([{ text: `word${i} ` }], i === slow - 1 ? "STOP" : undefined));
    await seconds(1);
  }
  if (!slow) event(whole(answer, "STOP"));
  response.end();
}

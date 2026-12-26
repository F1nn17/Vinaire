// Roadmap Phase 170: signs a new tab in to a forwarded app's own host by posting
// the single-use code from that tab. In the body of a form, so the code is in no
// address, history or log. The tab's referrer policy is relaxed to "origin": the
// app's host takes the code only with the Origin that asked for it, and under
// Vinaire's "no-referrer" a form's Origin would be "null".
export function postCode(tab: Window, url: string, code: string) {
  if (!url.startsWith("https://")) throw new Error("not an https address");
  const doc = tab.document;
  const referrer = doc.createElement("meta");
  referrer.name = "referrer";
  referrer.content = "origin";
  doc.head.append(referrer);
  const form = doc.createElement("form");
  form.method = "post";
  form.action = url;
  const field = doc.createElement("input");
  field.type = "hidden";
  field.name = "code";
  field.value = code;
  form.append(field);
  doc.body.append(form);
  form.submit();
}

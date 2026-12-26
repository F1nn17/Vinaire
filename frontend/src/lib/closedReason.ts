// The last line of a terminal or a log that Vinaire closed because of the person's Kubernetes rights is
// "[session closed: <reason>]" (backend internal/stream). This is what that reason means, in words.

const sentences: Record<string, string> = {
  "rights-revoked":
    "Your Kubernetes rights for this were taken away, so Vinaire closed it.",
  "rights-unverifiable":
    "The cluster could not confirm your rights several times in a row, so Vinaire closed it. Open it again once the cluster answers.",
};

// "" unless the whole message is such a closing line: what a pod prints around it is left alone.
export function closedHint(
  message: string,
  translate: (text: string) => string,
): string {
  const m = message.trim().match(/^\[session closed: ([a-z-]+)\]$/);
  const sentence = m ? sentences[m[1]] : undefined;
  return sentence ? translate(sentence) : "";
}

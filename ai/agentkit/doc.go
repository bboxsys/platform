// Package agentkit runs an agent that is plain code around one bounded
// model run: the agent loop with its caps, an in-memory file set the model
// reads through three tools, a structured-output tool, and the check of
// the evidence a model quotes.
//
// # Assembling an agent
//
// The code collects its data, puts it in a Files set, and runs the model
// over it:
//
//	provider, err := agentkit.GatewayProvider(agentkit.GatewayOptions{
//		URL: "https://gateway.example.com", Alias: alias, Token: token,
//	})
//	runner := &agentkit.Runner{Provider: provider, Logger: l}
//
//	files := agentkit.NewFiles(0, 0) // 128 KiB per file, 768 KiB in all
//	files.Add("alert.json", alertJSON) // an error means: note the gap, go on
//
//	res, err := runner.Run(ctx, agentkit.Spec{
//		Name:     "triage",
//		System:   systemPrompt,
//		Prompt:   "Start from alert.json.",
//		Tools:    files.Tools(), // list_files, read_file, grep
//		Submit:   &agentkit.Submit{Schema: schema, Check: checkEvidence},
//		MaxTurns: 20,
//		Timeout:  5 * time.Minute,
//	})
//	if err != nil { ... fall back to what was collected ... }
//	json.Unmarshal(res.Submitted, &answer)
//
// Any ai.Provider does. Tests take a scripted one:
// &agentkit.Runner{Provider: agentkittest.New(...)} plays canned turns,
// tool calls included, and records what the model was offered and shown.
//
// # What a run has
//
// Exactly the tools in Spec.Tools, plus Submit's tool when set; a call to
// any other name is answered by the loop as an unknown tool and runs
// nothing. Every offered tool may run (there is nobody to ask), so offer
// none that acts. There is no built-in tool, no shell, no file system and
// no network: the file tools read only the Files map, so no name the model
// writes reaches the operating system.
//
// A run is bounded by its turn cap, its timeout and what its tools may
// answer (Spec.MaxToolResultBytes a call, MaxRunResultBytes in all); what
// it spends is bounded by the budget of the identity its provider calls
// as. The timeout ends a tool that heeds its context, as the file tools
// do.
//
// # Submit
//
// With Spec.Submit the model hands its result in by calling the submit
// tool, whose input schema is the agent's output schema. A valid call
// records the input and cancels the run's context, so the loop ends
// without another model turn; Run reports that as success
// (StopSubmitted). An invalid call is answered with what is wrong and the
// model may call again; a second invalid call ends the run
// (StopSubmitInvalid). A model that ends its turn in text without
// submitting is asked once to submit. Check in Submit is the agent's own
// validation; its message goes to the model only.
//
// # Evidence
//
// What a model says of its data is checked against the data: have it name
// the file and quote the excerpt each claim rests on, and ask
// Files.Holds. An excerpt that is not there is a claim without evidence,
// for Submit.Check to refuse or for the agent to mark.
//
// # Logs
//
// Run logs one line when a run starts and one when it ends (turns, tool
// calls, tokens, duration, stop reason, a fixed error description), and a
// debug line per tool call (its name, whether it failed, the result's
// size). Never a prompt, a message, a tool's input or output, a token or
// a path.
package agentkit

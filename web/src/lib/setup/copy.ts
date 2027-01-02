/**
 * The words setup says that no served field carries: the welcome page, the empty
 * machine, the import and the finish. What the server serves (step titles, field
 * labels, options, refusals) is drawn as served and is not here.
 *
 * The first seven are the terminal's words too. They are declared in
 * internal/onboarding/setup.go, and setup.test.ts fails when the two differ.
 */
export const SETUP_COPY = Object.freeze({
  welcomeTitle: 'welcome to peasant',
  welcomeLead: 'set up peasant in three short steps.',
  welcomeLocal: 'this is entirely local, and nothing gets sent over the network unless you opt in to it.',
  noSessionsTitle: "didn't find any sessions",
  noSessionsBody: "scan again once you've used any of these harnesses.",
  leftOut: 'what you leave out stays out. choose it any time in settings.',
  logInSlow: 'if your browser says the login failed, stop waiting and try again.',
  logInUnfinished: "login didn't finish:",
  stillLoggedIn: 'you stay logged in. log out from settings.',
  ownPatterns: 'you can add your own custom patterns in settings.',
  importLead: 'choose which past sessions to bring into peasant. they are copied on this computer, and nothing is published.',
  importing: 'importing your sessions',
  imported: 'your sessions are in',
  importedNothing: 'the import is done',
  importStopped: 'import stopped',
  importUnfinished: 'the import stopped before it was done.',
  finding: 'finding your sessions',
  finished: 'peasant is set up',
  nothingImported: 'no sessions imported yet.',
  nothingNew: 'no new sessions imported.',
  importSkipped: 'you skipped importing for now.',
});

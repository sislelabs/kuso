# Changelog archive

Older release entries split out of the main CHANGELOG.md once it grew past 50 releases. Promoted out of the main file release-by-release.

## [0.38.1] — 2026-11-09

### Other
- Tell agents which vulnerability findings their repo can fix ([120ccbb](https://github.com/sislelabs/kuso/commit/120ccbbcec4b9a8f0dc46d51bb9fd9363ff86797))
- Apply OS security updates to nixpacks images ([1496d1b](https://github.com/sislelabs/kuso/commit/1496d1b09f6ccab7be54a4e1f53da8b8dd075db2))

## [0.38.0] — 2026-11-09

### Other
- Create new addons on current majors ([ace47d0](https://github.com/sislelabs/kuso/commit/ace47d0332c6de4eb061a91f8c4db08a1e6b14db))

### 🐛 Bug Fixes
- Fix RabbitMQ crash-looping after a restart and Meilisearch never starting ([e261877](https://github.com/sislelabs/kuso/commit/e2618770bbc771c32b9f7e570d43ac5ff778156e))

## [0.37.0] — 2026-11-08

### Other
- Pull the sandbox's Docker Hub images through mirror.gcr.io ([4247393](https://github.com/sislelabs/kuso/commit/4247393206398ea50edd8ccdcaf53707105b0c54))
- Upgrade Prometheus to v3.16.0 ([817278a](https://github.com/sislelabs/kuso/commit/817278ad9bdd5bace74cd5e956b7d346c2279187))
- Upgrade buildkit to v0.34.2 and the registry to 3.1.2 ([8c2a9ea](https://github.com/sislelabs/kuso/commit/8c2a9ea6981dfaf118d21bb037119b0ffca258ee))
- Build new static services with node:22 ([096a9b2](https://github.com/sislelabs/kuso/commit/096a9b2edee68673d2a35c1c6bcac119e94f666d))
- Pull S3 addon images from pgsty/minio and pgsty/mc ([2932fb6](https://github.com/sislelabs/kuso/commit/2932fb6410266d3d3783079129691fa215e12131))

## [0.36.0] — 2026-11-08

### Other
- Keep addon images current: scan, pre-pull and roll newer builds of their tag ([4c65b56](https://github.com/sislelabs/kuso/commit/4c65b56ed0dafb2ae67a0ccd5ab46802ccbc8d79))
- Let a second sandbox run beside another and pin its traefik chart ([995121f](https://github.com/sislelabs/kuso/commit/995121f1c66907a65cd6931052a909f454913cd5))
- Delete orphaned registry repos by default ([e8a50cc](https://github.com/sislelabs/kuso/commit/e8a50cc4ab6dc580c2e965fb1707545c952bb798))
- Show the environment selector in the phone header ([77ef2e2](https://github.com/sislelabs/kuso/commit/77ef2e270a76eb878f386dda11b6664e2eabb1b0))
- Say a reviewed source change deploys through its build ([8f72595](https://github.com/sislelabs/kuso/commit/8f72595a99d01479781859858ac3899bc04e83b4))
- Name a cordoned node and an early-closed build log stream ([d03247b](https://github.com/sislelabs/kuso/commit/d03247b3946d6e7381fe1dbbbab389d2ef7d4fdc))
- Match the Deploy settings to what pushes actually do ([4041da2](https://github.com/sislelabs/kuso/commit/4041da27b946ef90987a9973e2d565b19a44671c))
- Count nginx [emerg], [alert] and [crit] lines as errors ([ed4a51d](https://github.com/sislelabs/kuso/commit/ed4a51df60f98bde11b14c647b91c92ea99c43de))
- Stop "Applying changes" lingering after a rollout finishes ([df5f913](https://github.com/sislelabs/kuso/commit/df5f9132adb82628685286a0d159345c6542a598))
- Flag builds that never became ready as rollback targets ([feba6c8](https://github.com/sislelabs/kuso/commit/feba6c87b9fba87ee473e89d83dca774e19f8d45))
- Clear crash and alert notifications once they recover ([8d3d391](https://github.com/sislelabs/kuso/commit/8d3d3915ba743c7449bba5b053c25ef11fb28350))
- Block invalid ports and promise the real URL on image deploys ([5c74d32](https://github.com/sislelabs/kuso/commit/5c74d32ee731590a7a9dd17a20901fdb88027779))
- Say why a build that can't start is stuck ([9238281](https://github.com/sislelabs/kuso/commit/923828177bac465fd4e6e27797f7c6d6ebdf19ac))
- Build when a reviewed change touches the service's source ([49c0713](https://github.com/sislelabs/kuso/commit/49c07131853e2129bd297ae59bb810c858b11b5c))
- Scope service history to the live service's lifetime ([a2edf9e](https://github.com/sislelabs/kuso/commit/a2edf9e7c5a25b23d99eec421828f93030009f56))
- Link failed-cron notifications to the service's full page ([000422d](https://github.com/sislelabs/kuso/commit/000422d3a14e1bd154d53c9de258601ac5852e68))
- Point the Errors failure-state test at the panel's query ([4243bf6](https://github.com/sislelabs/kuso/commit/4243bf67a5594670a4186a368959c058e2e0f718))
- Say how often an alert rule notifies and give Off its own shape ([d606826](https://github.com/sislelabs/kuso/commit/d60682615501c542e1d2abb0452b78af78636cc2))
- Open log lines from the keyboard, wrap by default and say Streaming ([3da8cb7](https://github.com/sislelabs/kuso/commit/3da8cb7179a199280b8afaf197fcb31bdd0bce60))
- Name the metrics error card 5xx responses and draw sparse samples as stems ([ed0a25f](https://github.com/sislelabs/kuso/commit/ed0a25f6dd1ddd21201f9d996739e84a093659e9))
- Make Discord alert cards quiet and readable ([4308aa2](https://github.com/sislelabs/kuso/commit/4308aa265f966046e02d6e1db0516156efcf15b1))
- Link notifications to the service's full page ([8c43eea](https://github.com/sislelabs/kuso/commit/8c43eea74c84f8613f22ff5154b5258b8315cc62))
- Count an alert's all-clear as recovery, not attention ([c7da194](https://github.com/sislelabs/kuso/commit/c7da194d2647b9fb88d46cded1d527ae27aa79f9))
- Say why the traffic charts are empty ([67c6838](https://github.com/sislelabs/kuso/commit/67c683806fefc4d5443e15fb52989f2a62fa1976))
- Keep an error chain open until logship has stored all of it ([707842a](https://github.com/sislelabs/kuso/commit/707842ade2ab414f70eefcdbc1df78dbe3a9c48c))
- Land Change branch on the Branch field, focused and highlighted ([8b374fd](https://github.com/sislelabs/kuso/commit/8b374fd0d630229f80e40a3d8fe0946c627ed493))
- Put every marketplace icon on the same tile ([4837eae](https://github.com/sislelabs/kuso/commit/4837eae2a47c2a989a7c3fdf014d4fb3c83dbe8a))
- Give set-up teams a next-steps checklist on the welcome page ([4773259](https://github.com/sislelabs/kuso/commit/4773259e8a8b35489b78f7a77204b679bc4fa6df))
- Lead settings with missing backup coverage and trim the long Cluster group ([72864e4](https://github.com/sislelabs/kuso/commit/72864e45976db929d4c00b12fe58306310c23047))
- Log in to private registries and explain runtime limits in the image forms ([95a95b5](https://github.com/sislelabs/kuso/commit/95a95b58936f7115f2530895c619a2ebec7cfb5e))
- Explain a rejected variable name on Enter and put the pooler note on its group ([9244bdd](https://github.com/sislelabs/kuso/commit/9244bdd077512657be7b84b778a30a0bb180ff02))
- Keep the focused field clear of the staged bar and announce its count ([b16e1d6](https://github.com/sislelabs/kuso/commit/b16e1d66a73fd0c19350be1cc21b433c840ac052))
- Say how each settings card commits and land search on the field ([b251176](https://github.com/sislelabs/kuso/commit/b251176aa0ca4a537589346c341e126d71d724a6))
- Show Reverting in the health banner while a revert is in flight ([881779e](https://github.com/sislelabs/kuso/commit/881779ed9d6220f7a662341a62c944e3c92c3420))
- Check the registry for an image tag before deploying it ([a8074b8](https://github.com/sislelabs/kuso/commit/a8074b886344828ca5e4ec908928308b25bd9042))
- Lead a failing rollout with Revert and show why it crashes ([3dc5cb1](https://github.com/sislelabs/kuso/commit/3dc5cb1da4952e0681f9fdb4ec5f653460e7840d))
- State a build failure once and merge repeated pod events ([903db2e](https://github.com/sislelabs/kuso/commit/903db2ebd7295bf06f22ce123227fd508af16c79))
- Report why a service's container keeps crashing ([a902875](https://github.com/sislelabs/kuso/commit/a9028754630bcdfc7ff917c1b27d86f0ffb1d874))
- Shorten the full-page toast for Settings and Logs ([6ba3476](https://github.com/sislelabs/kuso/commit/6ba3476ea5a66056c19f18448d864775e8df2d0c))
- Align the peek and full page and open Settings and Logs in the page ([5a64b70](https://github.com/sislelabs/kuso/commit/5a64b7086c0ad03fff66b9dafbfd49f176e38bd9))
- Label uptime coverage as uptime ([b38fcf1](https://github.com/sislelabs/kuso/commit/b38fcf19a09c3fd58dc49a416d766f4968580e64))
- List cron jobs in the resource rail and the phone project view ([a21b200](https://github.com/sislelabs/kuso/commit/a21b2004284e559ae16380e427bd13d659a5a4be))
- Make canvas cards say what they are and what failed ([7309e3f](https://github.com/sislelabs/kuso/commit/7309e3f6aa288374ec1153d055ded7abb30ef4a6))
- Route canvas edges through their own ports and keep the opened node in view ([efa0751](https://github.com/sislelabs/kuso/commit/efa075129b839c6ca6cd26458549184c7ef6f88c))
- Check status-chip text contrast and tint the locked delete button red ([1b0d574](https://github.com/sislelabs/kuso/commit/1b0d574797a6c9256d39f3b897553cf274eeb892))
- Show the missing GitHub App notice once per project ([659716b](https://github.com/sislelabs/kuso/commit/659716b551c0650d4f0b0d3b9df3cebeacc05171))
- Tie settings copy to what the cluster and form actually do ([6e7b0c1](https://github.com/sislelabs/kuso/commit/6e7b0c161e3bb887445db8e9bfa2c42707a898ea))
- Count staged changes the way the review lists them ([41e52a5](https://github.com/sislelabs/kuso/commit/41e52a506e69fc97caf388dd18547044ebfe5288))
- Ask which addons a new service connects to ([46c7116](https://github.com/sislelabs/kuso/commit/46c7116a0e6be99df44c0eb8e8f6a4316c336873))
- Count failing services next to uptime coverage in the project strip ([8b23de4](https://github.com/sislelabs/kuso/commit/8b23de4b969351c3a86279310c0fc0a6a59e9997))
- Follow rollouts in deploy feedback and lead failures with their fix ([f5bea0f](https://github.com/sislelabs/kuso/commit/f5bea0f811f78b11d46bd0f4d99df37e4a943f8d))
- Mark never-ran tags inside folded image switches ([4828444](https://github.com/sislelabs/kuso/commit/482844491cd96bbe5e83083b7b07ada3a639c1fd))
- Count every log line in one level bucket and offer Load older in history ([535877c](https://github.com/sislelabs/kuso/commit/535877c6695975443e40cec88bb16087a78a7ae7))
- Edit alert rules in place and send a test notification ([53088b2](https://github.com/sislelabs/kuso/commit/53088b2f53157b5a906e95136c669d0ea711aaf6))
- Resolve error groups and filter errors since the current deploy ([b127404](https://github.com/sislelabs/kuso/commit/b1274040acf2338d57e99a194a98db04c8a139f3))
- Locate the failure line in the shown build log and link to it ([32b5393](https://github.com/sislelabs/kuso/commit/32b5393ca16bbad1e3e293ecb892dfe9fc80382a))
- Roll back image releases in the viewed environment and mark never-ran tags ([7dba724](https://github.com/sislelabs/kuso/commit/7dba724d055ec589e6d56ec4fd95261d6a662b52))
- Return only a delivery category from alert test sends ([7d3ad56](https://github.com/sislelabs/kuso/commit/7d3ad56b994eefdd378228d40db6c5e8865ef6c5))
- Edit alert rules and send a test notification for one ([ddaca0a](https://github.com/sislelabs/kuso/commit/ddaca0aeccef22d9809063bbc2dedbc225e9c309))
- Group nginx-style errors stably and let error groups be resolved ([2ac8fe4](https://github.com/sislelabs/kuso/commit/2ac8fe44eb165f067050a074941b26f19e4a56c6))
- Roll an image service back in one environment and record which images went live ([48647bc](https://github.com/sislelabs/kuso/commit/48647bcd787e960a6734efe11ea8d06dfbeaec93))
- Match the fatal-error page's muted text to the new tertiary colour ([28f8d13](https://github.com/sislelabs/kuso/commit/28f8d139c2ba2a03c50cf089085ec5c3e577e189))
- Leave enough room for the addon status row and CVE chip ([d4082b5](https://github.com/sislelabs/kuso/commit/d4082b5c2a5014f2994b5d848fe4e75750dd4c25))
- Announce rollout state changes and make header actions one tab stop ([d599252](https://github.com/sislelabs/kuso/commit/d599252c67bd9718d34ebc6ef14510f83762c9d6))
- Show a chevron on clipped tab strips and start phone logs unwrapped ([07a2815](https://github.com/sislelabs/kuso/commit/07a28153157ecaf8a7801ff47900b6a168deffa9))
- Shorten the errors-unavailable notice ([b471f46](https://github.com/sislelabs/kuso/commit/b471f4654d17592210601b7620d2db88cb9cb904))
- Widen addon cards for the CVE chip on the status row ([f96736d](https://github.com/sislelabs/kuso/commit/f96736da95abc05fb14edecda0cf6ec5d0dc1e8e))
- Align full-page workspace content with the header grid ([88f8352](https://github.com/sislelabs/kuso/commit/88f83528b2657105e65f1aeb623d241a2eec9ed4))
- Say errors are unavailable once per page and summarise folded project groups ([9742729](https://github.com/sislelabs/kuso/commit/9742729f2e93d8abe7b8fabac3849f6a68cfbad2))
- Fit canvas card names and show a one-line cause on failing cards ([7490cc1](https://github.com/sislelabs/kuso/commit/7490cc109acbeedd1b001de880566cb94f9c3762))
- Raise tertiary text contrast for small meta text ([3ab0ab3](https://github.com/sislelabs/kuso/commit/3ab0ab3ad8f57890e7a4a16505da6f6280634331))
- Drop the rollout_failing cause that repeated the server detail ([ecb0e85](https://github.com/sislelabs/kuso/commit/ecb0e85520931b8e21c4d004448d0a79bcd2d438))
- Say Not deployed for a never-deployed uptime check and flag missing error summaries ([0979224](https://github.com/sislelabs/kuso/commit/0979224619dc1b6fe064ce43996d8f0675f49404))
- Show failing rollouts with a revert, rollout outcomes on config changes and folded image flip-flops ([47348fa](https://github.com/sislelabs/kuso/commit/47348fa487c2c15c307e10d60cd0cc27c6ad71c5))
- Derive every service status and count from one selector, including rollout_failing ([d36f07d](https://github.com/sislelabs/kuso/commit/d36f07da58e2c740897ceb71e44fc0fdcfaabb9e))
- Record which revision a revert replayed ([4f0a4ff](https://github.com/sislelabs/kuso/commit/4f0a4ff4c9a62f054ede7cc16c13560d6a9261c1))
- Ignore finished pods in drift and send each pod's image reference ([1b712f3](https://github.com/sislelabs/kuso/commit/1b712f3cfff40e6a3c15dda0783528e421ed9697))
- Call a failed build of a deleted service branch a failure with a fix, not a non-event ([f3929ab](https://github.com/sislelabs/kuso/commit/f3929aba0516076558645fa31b8bf82c3236e6dd))
- Report a rollout whose new pods fail while the old version serves as rollout_failing ([3676e16](https://github.com/sislelabs/kuso/commit/3676e164853d4cb575e75d558218e72d07ae7230))
- Land newly created services and addon fix links on their full pages ([42d8766](https://github.com/sislelabs/kuso/commit/42d8766e0c6987d9fd3e562fb526d52a275399c2))
- Make the typed-name gated confirm button look locked, not broken ([8b6ecee](https://github.com/sislelabs/kuso/commit/8b6eceecb79d7fe39c2c3890c9ce26eb7b5d07dc))
- Count unlevelled log lines as other and give continuations their head's time ([92324c6](https://github.com/sislelabs/kuso/commit/92324c60c40a5e0bda2ae251891a25e44a57d9b1))
- Show exact tab counts and scrollable tab chips on phones ([dcf46c3](https://github.com/sislelabs/kuso/commit/dcf46c3a36a0f35c5320085bd9a1ae844692da17))
- Land marketplace deploys on the canonical service page ([a9dc4ba](https://github.com/sislelabs/kuso/commit/a9dc4ba51629351a5d48c9b29a31f0576d0ea027))
- Keep one remembered, resizable peek width across tabs ([e84fee6](https://github.com/sislelabs/kuso/commit/e84fee6af011122208a3d791949a7841ee58880a))
- Read every service status from one selector and fold the problem banner into the health strip ([3947825](https://github.com/sislelabs/kuso/commit/394782563f985c3e8a9911dc6ed985b76f570ba6))
- Open the alert rule dialog in place from a service's Alerts card ([fbb190b](https://github.com/sislelabs/kuso/commit/fbb190b90207706afdf9c44ec1d02a525a5881e5))
- Block adding a domain another ingress already serves ([fab6e75](https://github.com/sislelabs/kuso/commit/fab6e7518f17a764291772b4106e989ed5dc8daa))
- Grey out empty pooler keys in the reference picker and focus an inserted reference ([97ec522](https://github.com/sislelabs/kuso/commit/97ec522d757de5ce44c67bc9aab216ea71da5176))
- Keep the staged-changes bar off content and above the mobile nav ([77d8c0e](https://github.com/sislelabs/kuso/commit/77d8c0e3a734abc46fe370970706b06edc2a3982))
- Show the last health check test in the deploy review and confirm a failed one ([d3e5e5a](https://github.com/sislelabs/kuso/commit/d3e5e5a082374b486572a5ec5703f70babd5edc1))
- Split pasted image references into repository and tag and require a tag ([c243a51](https://github.com/sislelabs/kuso/commit/c243a5167eabc46cc5d1c3ac78a4bd89143637a7))
- Mount the staged-changes bar on the canvas and full pages and mark staged services on the canvas ([16aa8ee](https://github.com/sislelabs/kuso/commit/16aa8ee4287d61d36acf584c80d91ff9f53588b1))
- Underline active tabs in the accent and open notification targets as full pages ([7afb0fc](https://github.com/sislelabs/kuso/commit/7afb0fc11d8cbbbc9a1b327a68bd171845d8ec79))
- Show a not-found state for a service link that no longer resolves ([e180a9b](https://github.com/sislelabs/kuso/commit/e180a9be00715f5e2bd2be9563f7ca518120b71e))
- Open the full page from the canvas, the palette and phones ([fc9784c](https://github.com/sislelabs/kuso/commit/fc9784c2e846bfafe55e1af0ebc6089d04efcfbe))
- Split the service and addon overlays into workspaces a peek or a page can host ([3b05c51](https://github.com/sislelabs/kuso/commit/3b05c515ec4f92a68b9eddc16ab471432c644f5c))
- Open sign-in on a canvas preview and carry the card recipe to projects and empty states ([b5266ab](https://github.com/sislelabs/kuso/commit/b5266ab5fc1d459076ef4db3d539ad7d645faa6b))
- Draw the canvas as drafting paper with lit node cards and a status rail ([fb5466a](https://github.com/sislelabs/kuso/commit/fb5466abc908f712962331117e276bfed5b63cc0))
- Give kuso a display face, a sharper indigo accent and lit surfaces ([98cab81](https://github.com/sislelabs/kuso/commit/98cab810b96fef2a50653fadd2af8e4e644e8d53))
- Say deploying, not saving, in the settings card notes ([854710a](https://github.com/sislelabs/kuso/commit/854710a02c1c40b03de4d011598693776624bcb5))
- Settle the variables editor once a deploy lands and only mask secret-looking staged values ([24dc1fd](https://github.com/sislelabs/kuso/commit/24dc1fdfcb21ad41c8cc04a2159521557e1b199d))
- Stage variable edits and deploy them with the settings ([fe900fc](https://github.com/sislelabs/kuso/commit/fe900fc5c2f688d00dfbf7201212ec7433b167d0))
- Stage service settings edits instead of saving each card ([83d84c6](https://github.com/sislelabs/kuso/commit/83d84c601be187fb60f9e7155688c065aafc19fa))
- Record the staged-changes note in the audit log ([4e0b4d0](https://github.com/sislelabs/kuso/commit/4e0b4d04f4339e0759a5dab5b0392b409065fe70))
- Apply a service's staged changes as one env write so pods roll once ([b3e98a5](https://github.com/sislelabs/kuso/commit/b3e98a5a19c5525964d43b7c88a23594635859f1))
- Show what a settings change touched in deploy history and drop the unused trigger chip ([0e85ce2](https://github.com/sislelabs/kuso/commit/0e85ce262d53a80e79e76aeeece2908523d0b5d9))
- Show the auto-deploy pause even when the GitHub App is not set up ([c12e4fa](https://github.com/sislelabs/kuso/commit/c12e4fa86f478687de3e7708165056800ea23e31))
- Hide notifications for deleted services and add a project feed filter ([a85fc38](https://github.com/sislelabs/kuso/commit/a85fc3864b18c5337acafaa86e254618bd7e5dc9))
- Rework the alert rule form and status dots ([0ccbe96](https://github.com/sislelabs/kuso/commit/0ccbe963a7d8580ab6f810fad260e45c3142110e))
- Offer Retry when a stored build log fails to load transiently ([b1a8f08](https://github.com/sislelabs/kuso/commit/b1a8f086ed046c25188eca49ae95da37d59637d5))
- Show build triggers as muted text and drop build time on rollbacks ([4ce18d0](https://github.com/sislelabs/kuso/commit/4ce18d0166ad6c9e12a199efa000a5b665fd5acc))
- Reclassify old generic build failures from their archived log ([0a38e51](https://github.com/sislelabs/kuso/commit/0a38e51712cc973e93e6eaa7e03aee5047af61cd))
- Give image services a release history with one-click rollback ([477bc5b](https://github.com/sislelabs/kuso/commit/477bc5b3cac494362dc16cf9a1fca1f03c22ce3b))
- Hold the overlay on Keep editing, size log tools for touch and make Stop copy honest everywhere ([8c4fc36](https://github.com/sislelabs/kuso/commit/8c4fc36ff327a6969a5f8b560000cbbae1a45a2b))
- Tighten the never-deployed banner, widen Logs and Settings at 1440 and use the live URL on Deployments ([3d8a234](https://github.com/sislelabs/kuso/commit/3d8a234a6367a3e005804ba845d5b7b2f92d572a))
- Edit usage cost rates in a small form instead of the raw Kuso spec ([6531103](https://github.com/sislelabs/kuso/commit/6531103a25fb7d3ac13bb7cb91a9a7add36f6bd8))
- Lead the Backups page with coverage and overdue counts and point fixes at S3 first ([1f5da76](https://github.com/sislelabs/kuso/commit/1f5da76241cfd18dbd6b00cb1fd4218cd7ace8fd))
- Render addon-injected variables and addon references as the same chip ([0196fb2](https://github.com/sislelabs/kuso/commit/0196fb2edd2e3f887a002f3b5af8a1256b6ad3b6))
- Give phones a section picker and separate health tap targets, and fix overlay tab and scale input names ([1ee453d](https://github.com/sislelabs/kuso/commit/1ee453dec41ec5aa8dab347be10ba1d866129bd3))
- Open the Errors tab on the overlay's environment with an All environments option ([880168a](https://github.com/sislelabs/kuso/commit/880168a56b25b1acbed008b9a5a678d322501598))
- Drive never-deployed services from one first-run state and fit Stop and worker copy to ingress ([37d38a2](https://github.com/sislelabs/kuso/commit/37d38a2bb0b3d38549fcb4c05f75a91bc22f2056))
- Call the uptime ping Uptime, keeping Health check for the pod probe ([ab0ed83](https://github.com/sislelabs/kuso/commit/ab0ed8378fbc9e8c3841b5097c5f6f263eeb3f55))
- Say which environments each settings card and the variable list apply to ([d18be79](https://github.com/sislelabs/kuso/commit/d18be79bb45f1694cd4adc5692d0bc02c588f5f1))
- Guard every overlay exit with one unsaved-changes dialog and remember Expand per tab ([bcdb116](https://github.com/sislelabs/kuso/commit/bcdb11658a07b9aa6615f22dc94906989ca36651))
- Tighten the image form, template logos and mobile alert error copy after a look at 1440 and 390 ([ca7eaf3](https://github.com/sislelabs/kuso/commit/ca7eaf3d63f3b6e6f50c56e840b60d1418c19059))
- Treat container-prefixed kubelet notes as collector notes ([7829fd6](https://github.com/sislelabs/kuso/commit/7829fd6e368dd63ec168877fb734212f1040f246))
- Name the timezone on cron schedules and custom log ranges ([ac18e03](https://github.com/sislelabs/kuso/commit/ac18e03f648f18e480d3356e1fb2e8ef27954f5f))
- Collapse mobile recent alerts to a counted line with an error state and a server-side project filter ([c777e49](https://github.com/sislelabs/kuso/commit/c777e49c5fb87fa5ea4f3aed3dcfd51fd33fb552))
- Order the log buffer by time, move collector notes to their own strip and drop duplicate timestamps ([3b44ce9](https://github.com/sislelabs/kuso/commit/3b44ce978ce0b60ca56acf1188a03ee89497a155))
- Sort the project list view and mobile cards by status severity, then name ([547cc80](https://github.com/sislelabs/kuso/commit/547cc807dd849aa704603fbc222d741c3e22b947))
- Count failing and stuck services in the project headline, not just uptime checks ([9a0fd85](https://github.com/sislelabs/kuso/commit/9a0fd85752c66246f4fe8ae62fa824d350f8ca35))
- Open projects and services from the palette on Enter, drill into actions with → or Tab ([a24c8c9](https://github.com/sislelabs/kuso/commit/a24c8c96d5ab9701eac0b45b5e3beff987211ceb))
- Show the same live URL on the canvas menu, palette and first-deploy checklist ([34e5cff](https://github.com/sislelabs/kuso/commit/34e5cff6d8fcea5962837309a893ede63b233dd0))
- Keep canvas service names whole: badges get their own row and cards widen for long names ([df42326](https://github.com/sislelabs/kuso/commit/df42326b9eb1135204ba655d37f3a2e8e7c594c6))
- Keep the stuck image-pull reason stable across kubelet retries and drop the redundant rollout chip ([e31d135](https://github.com/sislelabs/kuso/commit/e31d1355c7deee6b20c4d9525e9610eb59ac0c01))
- Match the pod events section to the server's event shape ([6c3a91d](https://github.com/sislelabs/kuso/commit/6c3a91d4f70a5d805abcdff4d87a079e26939949))
- Count project card health with the Health page's buckets ([4781727](https://github.com/sislelabs/kuso/commit/47817274bca86720ccd4af634c04bbc73d5370a4))
- Read addon health from the server rollup in the addon overlay ([97a45a1](https://github.com/sislelabs/kuso/commit/97a45a197977a74705fd40127009689e0c65c7d0))
- Show Stuck with its reason in the overlay header and canvas card ([2d4a13b](https://github.com/sislelabs/kuso/commit/2d4a13bfeae1e9da7aaafa429c3467f0d9a13267))
- Count only current pods in instance and replica counts ([37d3ddb](https://github.com/sislelabs/kuso/commit/37d3ddb9d32c452cefa1dab95dadca581731f7b5))
- Keep env state details from repeating the state ([d37085b](https://github.com/sislelabs/kuso/commit/d37085bf7bc081ff0f633795cfa4cb8a2f98bcde))
- Read stuck and addon pod readiness from the server everywhere ([f6d8ce9](https://github.com/sislelabs/kuso/commit/f6d8ce98f7c7494fa8d14d18df5183047efcd4b3))
- Mark the kubelet's missing-container-logs line as a warning ([642bbde](https://github.com/sislelabs/kuso/commit/642bbdeabb4a8e88023b9f67df56a69d9d1dae0c))
- Expose node pressure conditions in the node list ([449bb94](https://github.com/sislelabs/kuso/commit/449bb9499b013774cb8d11dee958e5a789e2a6ee))
- Fold pod readiness into the addon list status ([466b110](https://github.com/sislelabs/kuso/commit/466b110bc4e79b83f509dd9315b554cca768d3d1))
- Report stuck rollouts, current pods and pod events for services ([74aaefd](https://github.com/sislelabs/kuso/commit/74aaefda9959edb4aeefdb70059c6f1f5fd14272))
- Show the same live domain, version label and calm rollback chip across canvas and overlay ([87aee8f](https://github.com/sislelabs/kuso/commit/87aee8ff794eaaf523f7a1983dc46d46d13d04d8))
- Tidy the overlay on phones and colour Deploying like everywhere else ([5dccb6d](https://github.com/sislelabs/kuso/commit/5dccb6de8b2a41e02d3d5205bf22fbee80ba884a))
- Stop repeating the failure cause and name addon versions one way ([0170953](https://github.com/sislelabs/kuso/commit/0170953d41ddb50fe500bbb17046d1d958ea0507))
- Show the exact DNS record to create when a custom domain is added ([0a5860e](https://github.com/sislelabs/kuso/commit/0a5860e0e675ab9c37251f19a274d4478dbcc338))
- Flag env references an addon doesn't provide and offer the fix ([c6df06e](https://github.com/sislelabs/kuso/commit/c6df06ecad25f7cb2c5f0102468c912c1f31604e))
- List a service's alert rules in its settings and keep New alert scoped to it ([fb5a913](https://github.com/sislelabs/kuso/commit/fb5a913a8b647347c8b470cba29744d122ccfaec))
- Show the service's pod events inline on Deployments ([d310210](https://github.com/sislelabs/kuso/commit/d310210e3dc25e4242c83d78eaf3ba752becdb76))
- Show an image service's image and tag under Source and link the banner to them ([c9ef03f](https://github.com/sislelabs/kuso/commit/c9ef03f9beb23d8932251c211718bae813a9ac7b))
- Make empty metrics one line and name sampling gaps instead of counting samples ([0f7fe39](https://github.com/sislelabs/kuso/commit/0f7fe39dfc69077bf4fc83769fdbc8ce3282f35c))
- Keep the service header steady and hide actions a fresh service can't take ([f243958](https://github.com/sislelabs/kuso/commit/f243958f74fdacabcd3b9f87e123d14359b55fbe))
- Title builds by commit subject and show rollbacks as neutral, pinned events ([3cac362](https://github.com/sislelabs/kuso/commit/3cac362e40fc874bfb8dcfaa38f38e9c410a8750))
- Mark date changes in logs, say in view on level chips, keep a compact clock on phones ([1577c94](https://github.com/sislelabs/kuso/commit/1577c94f625cd94df7fe7bcc1404a319f1405d1e))
- Collapse repeated mobile alerts and wrap their titles ([82bf011](https://github.com/sislelabs/kuso/commit/82bf011d6f9b54f881c1ba526abeeca241bd273a))
- Resolve a service's shown URL the same way on cards, canvas and list ([aafcf83](https://github.com/sislelabs/kuso/commit/aafcf83218cb0e61929ba43768d934ea0169cfdb))
- Show node pressure on the nodes page and nav, dedupe roles and time out the package check ([3d42d9f](https://github.com/sislelabs/kuso/commit/3d42d9f9fc9fb2ea7c035f7b54adedebc6f8156b))
- Link failing health checks in the canvas strip to their service ([22eccdd](https://github.com/sislelabs/kuso/commit/22eccdd6ceaa685fb00b439ef656d73821988df4))
- Spell out project card status as live-of-total with the shared status colours ([9da27f4](https://github.com/sislelabs/kuso/commit/9da27f4ca1f0f27f917e53d527ed57d9d2a6283d))
- Teach the UI about live-build rollbacks, unreachable git hosts and disabled update checks ([73d83d8](https://github.com/sislelabs/kuso/commit/73d83d8741679be6320a084ad0053c28b707c9a4))
- Give the canvas card's URL the full row ([d0d75a8](https://github.com/sislelabs/kuso/commit/d0d75a8187348ea67ec02b6f6c62591b3c238c1d))
- Show the commit an env actually runs on the canvas ([ad586b5](https://github.com/sislelabs/kuso/commit/ad586b5135329213a9d69106555318c32ef7afcc))
- Serve the running version even when update checks are off ([bd1310d](https://github.com/sislelabs/kuso/commit/bd1310d51a9519d075938830c503f509608a480f))
- Show default alert thresholds and plain JSON for invites in the CLI ([f5f2a8c](https://github.com/sislelabs/kuso/commit/f5f2a8c0f75416dc8a3e214d8a12c0748b7b1817))
- Classify clone failures that can't reach the git host ([fbdcde8](https://github.com/sislelabs/kuso/commit/fbdcde8b12ce7477164631977263eb1210f8a14e))
- Keep a service's branch in kuso apply when repo is omitted ([d75bb38](https://github.com/sislelabs/kuso/commit/d75bb3833072603ead4f44973732c9250acfa23e))
- Group errors that differ only in ids, timestamps or durations ([d866d5f](https://github.com/sislelabs/kuso/commit/d866d5fbfa05774c22c6d1cc4eb3d68b5a2a16c4))
- Stamp a deploy time on image-runtime services ([7568189](https://github.com/sislelabs/kuso/commit/7568189905fa591dcbf12b1c6a74c3be0b8d6d54))
- Stop drift reporting a rollout or port change that never lands ([b69759a](https://github.com/sislelabs/kuso/commit/b69759aa78a1ab65159514f40662f644ae83f5b2))
- Roll fromService workers back with their source service ([5bb0d1f](https://github.com/sislelabs/kuso/commit/5bb0d1f116014e31bc6d65722934cfb16fa4fad5))
- Render bell notifications through the shared humanizer ([59cf724](https://github.com/sislelabs/kuso/commit/59cf724c24a89c1013d2c748a2398a63a2712d28))
- Show Degraded in the service header when replicas are short ([63a6f28](https://github.com/sislelabs/kuso/commit/63a6f28408fcbed91c862e5bfa74235153470e9c))
- Show the new service's URL next to the create buttons ([ac6951d](https://github.com/sislelabs/kuso/commit/ac6951dec6a1d72c85148635e2487d5dc946fb3a))
- Let the service panel expand to full width and remember it ([f287c62](https://github.com/sislelabs/kuso/commit/f287c62e992b512d2845e7c27aafaadbd6189ce5))
- Scroll the shortcuts sheet on short windows and label panel shortcuts ([68dd47f](https://github.com/sislelabs/kuso/commit/68dd47fa655085dc4213857cb9b15a83d7e1ff8b))
- Match the service header status to the canvas and flag slow rollouts ([e5d27b5](https://github.com/sislelabs/kuso/commit/e5d27b58bf81a18b21e78a873e0eaaf86c112eeb))
- Show the DNS record table whenever a custom domain's record is wrong ([114247b](https://github.com/sislelabs/kuso/commit/114247bbae4766f65ccaba2f90727526d6faa744))
- Pick the alert rule environment from the project's environments ([a67454e](https://github.com/sislelabs/kuso/commit/a67454e26e2121b24f826969de1f397b8ffc1506))
- Title error groups without the log prefix and add Alert on this ([746635e](https://github.com/sislelabs/kuso/commit/746635ea05eb98779dc01885b6a0d5f41a44e4e8))
- Order the replayed log backlog by time and flag plain-text ERROR lines ([e92efcc](https://github.com/sislelabs/kuso/commit/e92efcc8559525214bec1e3550f823f9c96dd12b))
- Name the next step on failed first builds and block retries that can't succeed ([1007e46](https://github.com/sislelabs/kuso/commit/1007e469a195700b29ffe35375ab461fd29f4333))
- Use short service names in cron labels and raise sub-12px text to 12px ([34797e4](https://github.com/sislelabs/kuso/commit/34797e4d7dfdcf0853b247d06d2bac97146283e0))
- Give every disabled save and action button a reason ([f2b267c](https://github.com/sislelabs/kuso/commit/f2b267c1d07b0361a146fea4d576e61e69484100))
- Fold overflowing overlay tabs into More on phones too ([f24ec1e](https://github.com/sislelabs/kuso/commit/f24ec1ef9210d32c36d6c498d01194f54e9c0cb5))
- Name the failing channels in the delivery notice and label alert kinds ([e1ea764](https://github.com/sislelabs/kuso/commit/e1ea76426fd50fcf2fdaa178e7e000a97610ecd7))
- Show audit entries as human actions with resolved user names ([76f73d9](https://github.com/sislelabs/kuso/commit/76f73d9328c60c3d0ddf138f51cb42243a4671b1))
- Stack health strip values under a dotted label and grey out paused checks ([c6109f8](https://github.com/sislelabs/kuso/commit/c6109f8773a9c73fbedee7da0ab536eeb64d5134))
- Keep the notification glyph regex lint-clean ([805d8de](https://github.com/sislelabs/kuso/commit/805d8dec720b3bad1001ac1105d5770c802ba8c4))
- Fit the canvas to its content, show edge toggle state and open the list on narrow screens ([d4c4738](https://github.com/sislelabs/kuso/commit/d4c473881789224d7eeccd8222daf35314fbf57a))
- Let health strip values wrap, fit the list view at 768 and name the env in Metrics ([8a04f12](https://github.com/sislelabs/kuso/commit/8a04f126274a8c657e1d10117f48384efee9d342))
- Humanize notification text in the mobile incident view ([96cfe6e](https://github.com/sislelabs/kuso/commit/96cfe6e7181b5d57c35c9aa74c68266b9d936b2d))
- Count only signed-in users as active and show the viewer as active now ([1176233](https://github.com/sislelabs/kuso/commit/1176233503ee629b2c549b8ba99a2ca81ec23bfe))
- Show a project's auto domain while its custom domain isn't serving ([380535a](https://github.com/sislelabs/kuso/commit/380535aea777d8108e178022ad7bd2ab95346455))
- Read uptime, replica counts and errors one way, scoped to the viewed env ([45ab857](https://github.com/sislelabs/kuso/commit/45ab85735a0e368ba77c686864d75a3f3b50d35d))
- Format CPU one way across cards, canvas, metrics, usage and nodes ([cddc46e](https://github.com/sislelabs/kuso/commit/cddc46e412ccae68f8a1f9ab4876eb4606b8b057))
- Mount the service health strip and show the addon's running version ([4ac17ff](https://github.com/sislelabs/kuso/commit/4ac17ffdaf2805d2c9cd28cbdef01cbda8b90751))
- Underline the marketplace updates link so it reads as a link in light mode ([4a1648e](https://github.com/sislelabs/kuso/commit/4a1648ec1c34b49dfdfe0caebc2d5cd402f6e158))
- Align detected-settings labels with and without a provenance marker ([570f6be](https://github.com/sislelabs/kuso/commit/570f6bed9daad55fe8f169b62be17611daf2f50c))
- Put the repo owner filter beside the search and shorten ages on mobile ([64f45d6](https://github.com/sislelabs/kuso/commit/64f45d6535b533e1882cdaea6bc7f4f6fa4d0b9b))
- Point admins at updates when the marketplace catalog is small ([ee73c6c](https://github.com/sislelabs/kuso/commit/ee73c6c5132986e00cb5f436847729a26148143d))
- Open the welcome stepper on the first step not yet done ([c47e550](https://github.com/sislelabs/kuso/commit/c47e55022a58faeb4e0893cf0c8ef20fc9058ac4))
- Stop claiming kuso read the repo when detection failed ([31628eb](https://github.com/sislelabs/kuso/commit/31628ebaa373a5b2d02d27d44f1140615b376805))
- Sort the repo picker by last push with an owner filter ([ec719eb](https://github.com/sislelabs/kuso/commit/ec719eb3193638a425e0ed38ea93e6bc7e4aa3f1))
- Return GitHub repos most recently pushed first with their push time ([b8ef9aa](https://github.com/sislelabs/kuso/commit/b8ef9aab7829288e8173884b144ed7d79839892c))
- Restrict .env.example import to project editors ([a0a5633](https://github.com/sislelabs/kuso/commit/a0a5633587ca54d8ed666c7b425828634d8a46fb))
- Import .env.example keys and label secret and empty addon rows ([db3e540](https://github.com/sislelabs/kuso/commit/db3e540eef0d23eefdca452a905e45eab2ce1eb9))
- Mark the Domains card as applying changes immediately ([e2efb4c](https://github.com/sislelabs/kuso/commit/e2efb4ca9d73abe346b96074e3a1c36254e929ae))
- Serve a service repo's .env.example keys for import ([77d08a9](https://github.com/sislelabs/kuso/commit/77d08a9d5b3fabb87eb91ae2f1bda59ba6e0aba0))
- Name the keys a secret change touched in revision history ([320c1ad](https://github.com/sislelabs/kuso/commit/320c1adf5703ee772bd9664e00bcc88f58b930d4))
- Open alert rules to project editors with project and service pickers ([2db6d1f](https://github.com/sislelabs/kuso/commit/2db6d1f06236fdb5ec9b6ab45360a6b4b8123edf))
- Let project editors manage their project's alert rules ([c0ee90f](https://github.com/sislelabs/kuso/commit/c0ee90f6b747ba214b2bdd831e6014a1161f8bf9))
- Expose an addon's running version from the pods response ([5cbc355](https://github.com/sislelabs/kuso/commit/5cbc355f457463e40bb727f2000dade435c57661))
- Report the running image and version of an addon's datastore pod ([26a9335](https://github.com/sislelabs/kuso/commit/26a933556303bed4a7c0a58d023ca193519d4c8f))
- List Alert rules for project members and stop promising marketplace apps the catalog may lack ([6b838e3](https://github.com/sislelabs/kuso/commit/6b838e383a3827c0e30395e6835eb62f6753721e))
- Show a green dot for no failing backups with the coverage gap as an amber caveat ([4a2d114](https://github.com/sislelabs/kuso/commit/4a2d114e41d37fc556e24e7dfba9fc868f38e384))
- Keep canvas badges on one row and read deploy age, domain and stats from project facts ([acc6ec7](https://github.com/sislelabs/kuso/commit/acc6ec740512c6498afd9794805c8897662a47d1))
- Name addons like services in the overlay and offer the fix next to a blocked Back up now ([4918490](https://github.com/sislelabs/kuso/commit/4918490883b8302808a5fece64d0ef50a5e5b2ab))
- Explain every disabled action and keep Save disabled until something changes ([657f08c](https://github.com/sislelabs/kuso/commit/657f08ca9e300307d2add2e6e6ad4c2906187e03))
- Show scroll fades on mobile overlay tabs, pin the newest Rollback, honour reduced motion in scripted scrolls ([ed2c1f0](https://github.com/sislelabs/kuso/commit/ed2c1f097dab841f10845a91af2388b1653fcdc0))
- Return focus to the canvas node or list row that opened an overlay ([46ffd25](https://github.com/sislelabs/kuso/commit/46ffd25f0b7033c41733f004e705e221728146ee))
- Keep popover focus rings unclipped and dim the canvas less behind overlays ([224b7a0](https://github.com/sislelabs/kuso/commit/224b7a01d21137fffd75c48ac72b81b150da063e))
- Mark bell notifications read only when opened or on Mark all read ([467a836](https://github.com/sislelabs/kuso/commit/467a836e2e490d9b7afbf69297fff10a7b83e0f3))
- Use the scrim token for the cron dialog backdrop ([8075445](https://github.com/sislelabs/kuso/commit/80754457fb940711021a4fe4d90ff59fe6b3c285))
- Pick the project's headline domain by base domain, apex and service name ([5c340ec](https://github.com/sislelabs/kuso/commit/5c340ec4026fb3bdf9f1782a7b25ecc71234048c))
- Render every activity actor the same way and expand long messages in place ([502a0ae](https://github.com/sislelabs/kuso/commit/502a0ae16bcb4b505a22f25f3c6baf3d556ab9d5))
- Count addon backups against one denominator and state the usage page's scope ([3e292fe](https://github.com/sislelabs/kuso/commit/3e292fe17b93bbf72c28a56db1eccd11bb1a8988))
- Show last seen, an Invited state and only live invites as pending on the users page ([b615b07](https://github.com/sislelabs/kuso/commit/b615b0786063d64081871e55875ad98c09843b08))
- Word missing-endpoint notices from the server's answer, not a version guess ([dcd5f56](https://github.com/sislelabs/kuso/commit/dcd5f565ef13f04395fd2d2674466b0d37f77b5a))
- Show replayed log backlog without fabricated times and relate error-line counts to error groups ([6c0ef51](https://github.com/sislelabs/kuso/commit/6c0ef51543b68bc190ad70e076e0d611466a974c))
- Store the user id, not the username, on terminal and port-forward audit rows ([fbd6c7f](https://github.com/sislelabs/kuso/commit/fbd6c7faab116939b3888b25a9c847a4f695d2da))
- Record last sign-in for OAuth and invite logins and bump it on authenticated requests ([885460d](https://github.com/sislelabs/kuso/commit/885460d7a9c1c6134f015616ee22017883aaf5ac))
- Group multi-line errors into one occurrence and hide old split groups ([0c074ea](https://github.com/sislelabs/kuso/commit/0c074ea4aa4c3ab407fd603374d4b71a4a1c96e1))
- Describe marketplace deploy failures instead of showing the raw error ([6862d0c](https://github.com/sislelabs/kuso/commit/6862d0c2ef77f915a389eb45315777da188acb7b))
- Gofmt Go files touched by the UI uplift ([5be1f4c](https://github.com/sislelabs/kuso/commit/5be1f4c5905d6b89e31c53d94799a0071db68246))
- Keep the healthcheck blast radius and patch type in the shared modules ([929baa7](https://github.com/sislelabs/kuso/commit/929baa7a455fff98d68e3cc9a0fea1911591fe73))
- Route raw error toasts through toastError ([4e81aff](https://github.com/sislelabs/kuso/commit/4e81affc1499e5f2ca0a793542f75cd93b5f972a))
- Return GitHub's real status from detect-runtime ([1a2db8c](https://github.com/sislelabs/kuso/commit/1a2db8c53305779af771baaed9bed4a0faba9b21))
- Explain repo URL read failures instead of showing the raw fetch error ([3830931](https://github.com/sislelabs/kuso/commit/3830931edcf9f32a0b74e9823a54f981d8a0838f))
- Read every error badge from the shared project error summary ([ef910e5](https://github.com/sislelabs/kuso/commit/ef910e55ca3343d75a2337e331db339950abd021))
- Offer a Skip to canvas link on the project canvas ([a912f8c](https://github.com/sislelabs/kuso/commit/a912f8c0f1ade946cdfad1a93e954b1ab4cbcb65))
- Rank a service named like the query above variables and actions ([098561b](https://github.com/sislelabs/kuso/commit/098561bd4b31557874512ea68cf5a7b81dbf1626))
- Use one chevron on new-project option cards and tighten marketplace cards ([75983ef](https://github.com/sislelabs/kuso/commit/75983efeee88f230c4b4e04e0bb8f6ee28d42bbe))
- Track a project's first URL and tune the page for narrow screens ([b6de13a](https://github.com/sislelabs/kuso/commit/b6de13a7b2513320aadeb1b7f3cca4a509074178))
- Make the canvas one keyboard stop with tidy routed edges ([7c4a1a9](https://github.com/sislelabs/kuso/commit/7c4a1a99f8873b4da880a162feb9cd9c97043997))
- Give every marketplace app a real logo and flag unsafe first runs ([efa213e](https://github.com/sislelabs/kuso/commit/efa213e4bc6e22187f6e1893408ca8fb7ca78993))
- Explain why repo detection failed and never strand the user ([a56b508](https://github.com/sislelabs/kuso/commit/a56b508cbbb65e92c93367f970ce220e31b4c9d6))
- Rank the palette by current project, recents and stars ([7c1935a](https://github.com/sislelabs/kuso/commit/7c1935a2b048c0e2649aebe9e8c8d7c60e39eda4))
- Badge the Errors tab with the shared 24h error count ([9960578](https://github.com/sislelabs/kuso/commit/996057845b227101b6f4a494ad8b2e9504559bd2))
- Stop storing log lines twice after a leader change ([4a9af83](https://github.com/sislelabs/kuso/commit/4a9af83e21e0d1edff64dc810a7f00474a12dfca))
- Leave deleted services out of the project error summary ([e9347b5](https://github.com/sislelabs/kuso/commit/e9347b5d72c6013bcbd57b3aa667b22ccdaed024))
- Show the app health rollup at the top of the Health page ([3703396](https://github.com/sislelabs/kuso/commit/370339643f8e7acfa4762bb8161411ce5079b546))
- State sample counts on sparse metrics and explain live-only resources ([0530a36](https://github.com/sislelabs/kuso/commit/0530a365ded2e7357f268cf8508362c2aa5713eb))
- Leave a gap in live resource samples while no replica reports ([93a9d02](https://github.com/sislelabs/kuso/commit/93a9d028a1d48d9d5630f12621ccc22e34d6b9e5))
- Draw sparse metric series as dots instead of filled spikes ([4e0b2d6](https://github.com/sislelabs/kuso/commit/4e0b2d66315c95dd61b1f23deaf74bb5398a15d8))
- Give errors one definition and label the deep link with its time ([b635709](https://github.com/sislelabs/kuso/commit/b63570994128c4f7db72b051e890d6113e98f21d))
- Show absolute arrival times and label level counts as lines ([f3eb3b0](https://github.com/sislelabs/kuso/commit/f3eb3b04547ca6d53262a3a03fbb21eb5bb0dd2d))
- Count only runtime output as a service's errors ([949dfc8](https://github.com/sislelabs/kuso/commit/949dfc8216cff29be84cc1b72b4f086fa3705f97))
- Describe confirm dialogs and their typed-name input with the consequences text ([578be45](https://github.com/sislelabs/kuso/commit/578be452b18be284a1fb58618260c16963b28fdb))
- Make deploy history scannable: quiet actions, failure inline, config rail ([6cb19c6](https://github.com/sislelabs/kuso/commit/6cb19c68521569cf0d1dc4f99b1e1db1d5d9041e))
- Derive a failed build's step and a newer failed release from build data ([522df02](https://github.com/sislelabs/kuso/commit/522df02ad1cca251207b73bd0c5e0015f0a34ff5))
- Keep one Back up now and the same backups summary across the addon overlay ([fc39d9a](https://github.com/sislelabs/kuso/commit/fc39d9a0721aff2c3f6cb58501b6fc63cf729c63))
- Diagnose stuck certificates in the Domains card ([4c19126](https://github.com/sislelabs/kuso/commit/4c191263a4b4ff1a08aaf1d464ffd6c727e6acda))
- Let an explicit domain re-check skip the status cache ([8b51f2f](https://github.com/sislelabs/kuso/commit/8b51f2f6ce21a0860424cfaa2efc8207b285fb40))
- Explain why a domain's certificate isn't serving in domain status ([944707e](https://github.com/sislelabs/kuso/commit/944707e6366ea82ca3fe5a46911f32820fd0ba42))
- Settle in-overlay jumps to a settings card once cards above it load ([5547834](https://github.com/sislelabs/kuso/commit/55478341124289e5a0a5d347b8c66be02940217e))
- Show Shell on desktop and let overlay tabs scroll sideways on phones ([2a31254](https://github.com/sislelabs/kuso/commit/2a3125447e1bc4700398190a722eb85fa587ed9f))
- Keep the open service or addon overlay and its tab in the URL ([6ac3dcc](https://github.com/sislelabs/kuso/commit/6ac3dcc34d742847943ea8a3219106c8169f0908))
- Accept health check edits on service PATCH ([bff2cbe](https://github.com/sislelabs/kuso/commit/bff2cbe70d342d5ebb5ed1cdbb8f59a37c936934))
- Let the addon overlay report tab changes so the page can mirror them in the URL ([90cafab](https://github.com/sislelabs/kuso/commit/90cafab90501f79d05faccceedbb71109673ee56))
- Tighten usage and backups status copy ([09c3f69](https://github.com/sislelabs/kuso/commit/09c3f69459080a7c14247f91454ce7e5f2b1745e))
- Align users table headers with their columns ([3ee1af3](https://github.com/sislelabs/kuso/commit/3ee1af367737c0ffa0f46b3a758cdb03f146afec))
- Use switches for on/off settings across settings pages ([90b4288](https://github.com/sislelabs/kuso/commit/90b4288c018da7df52a880e7dfe4785c8dfbfc02))
- Support several skip links with a useSkipTarget registry ([e8d4830](https://github.com/sislelabs/kuso/commit/e8d48307ca99859d570f7b3f9e91c73f619e7d16))
- Draw one focus ring on every focusable element ([3257b0e](https://github.com/sislelabs/kuso/commit/3257b0edf54d65cbc299b3300bf4d3fa522e2bdf))
- Give the light-mode primary button a saturated green so it reads as primary ([4a5f578](https://github.com/sislelabs/kuso/commit/4a5f578f48796a0f3ec40110b5426ac731a4e6c1))
- Make the usage page count match the projects page and speak plainly ([eb620a5](https://github.com/sislelabs/kuso/commit/eb620a5e657206d71236f47acb37202d2fd11c0d))
- Tag usage rows as project, platform or deleted ([630e8f0](https://github.com/sislelabs/kuso/commit/630e8f031bc1dd789fa7874b84470c5e0d1ba855))
- Turn the settings landing page into a status board and collapse sidebar groups ([b79cc75](https://github.com/sislelabs/kuso/commit/b79cc7575aeea6844a16454cbe74d8cd12dce1ba))
- Use a switch for alert rules and accept prefilled create links ([b5d4b69](https://github.com/sislelabs/kuso/commit/b5d4b69e66c24f30d4dd2ee43393efa4561eb233))
- Confirm role changes on the users page and order the actions column ([9cf5ae6](https://github.com/sislelabs/kuso/commit/9cf5ae6e8fd2e6aa743a2fc3481e51374e2e1f35))
- Default the bell to what needs attention and keep successes out of the badge ([c9e0ccf](https://github.com/sislelabs/kuso/commit/c9e0ccf9d56b3ab470fcef72706bf092691c7ef2))
- Let the notification feed and unread count filter to events needing attention ([9b96f4e](https://github.com/sislelabs/kuso/commit/9b96f4e2a269c2ff456ef053e2abdfe302aff34b))
- Close the Gitea installer and Vaultwarden open sign-up ([025c8f5](https://github.com/sislelabs/kuso/commit/025c8f5c12c1c8faab190a247254fc49eaaa71d2))
- Pre-seed admins and close public sign-up in marketplace apps ([e78b5fe](https://github.com/sislelabs/kuso/commit/e78b5fe2edef12d209af3ebf44f4a74ee94827ac))
- Drop marketplace apps that open setup to the first visitor ([e0e24ce](https://github.com/sislelabs/kuso/commit/e0e24ce88342e4ce275f99422fe8df26dbd0d666))
- Render every marketplace template in the catalog test ([8828f9e](https://github.com/sislelabs/kuso/commit/8828f9e487dc69abe0b4f218d4a7aad4cd0224d2))
- Move Stop and Restart into an overflow on mobile incident cards ([1e55ee3](https://github.com/sislelabs/kuso/commit/1e55ee31b456a0e4a1b63c11f8d4e0ab5dad523f))
- Stack the projects toolbar below 1024px so filters don't run under Sort ([b0ad4e3](https://github.com/sislelabs/kuso/commit/b0ad4e3ac05cd3eda11075b2be892c573fc9ec73))
- Use the shared status vocabulary for canvas and list labels ([545797b](https://github.com/sislelabs/kuso/commit/545797b112e2eb30eb67eb168fc4b410592fc5bf))
- Let the add-service form return to the detected-settings summary ([ae9bfe3](https://github.com/sislelabs/kuso/commit/ae9bfe3426eb32cd43ec9fc30e2a23b1a6a7baf4))
- Give owned pages the shared header with title-matching breadcrumbs ([e72ea0d](https://github.com/sislelabs/kuso/commit/e72ea0d1778b6e38f090a3a74aaced2620073697))
- Lead add-service with a deploy-now card of detected settings ([929c862](https://github.com/sislelabs/kuso/commit/929c86284d5c97e58627297217b72dcd111d5287))
- Wrap canvas node badges under the name instead of truncating it ([6d9578d](https://github.com/sislelabs/kuso/commit/6d9578d9c28c2bcee47c8829770dd37e2f760e95))
- Restyle project settings as cards with a save per card ([6358239](https://github.com/sislelabs/kuso/commit/635823962d0b86c4211ddfbf9fcf0b084b0f3c02))
- Show 24h log errors on project cards apart from Failing status ([acb0737](https://github.com/sislelabs/kuso/commit/acb073700c660c7c90f927654ec19a40c4b590f5))
- Keep project view in the URL and calm canvas edges until hovered ([3526387](https://github.com/sislelabs/kuso/commit/3526387ba5e04f57565ce14dfa042d7f8922cf8b))
- Offer service actions and settings pages from anywhere in the palette ([304fa38](https://github.com/sislelabs/kuso/commit/304fa38a81b3d1a9e25058d345069f168e3540ac))
- Give production-affecting confirms one caution style and calm the pending-change chips ([c7283e2](https://github.com/sislelabs/kuso/commit/c7283e2df055349ea9a178f1feda6d34256c596d))
- Use the shared service status words in the status pills ([5d32e38](https://github.com/sislelabs/kuso/commit/5d32e382f799c002bae248a1a08cd68a85be06f0))
- Call a sleeping deployment Sleeping, matching the status vocabulary ([e0de0dc](https://github.com/sislelabs/kuso/commit/e0de0dcee03253d8b5a4c09d02da44d59ecf0bf3))
- Open logs from a metrics chart click in the service overlay ([4e785bd](https://github.com/sislelabs/kuso/commit/4e785bd4a9be8136e5843e271774ca311d4108df))
- Give the dark primary button more colour so it doesn't read as disabled ([2c9a78b](https://github.com/sislelabs/kuso/commit/2c9a78bba2f304fdff384903c3bfe8f9864b83c4))
- Put Redeploy beside Restart and Stop in the header and walk the first deploy to live ([ef2b85f](https://github.com/sislelabs/kuso/commit/ef2b85fb2f6e3a7c3b9b700e00f54721771f0b1f))
- Name kuso's build containers and reuse the row title in the rollback dialog ([a4a3d5c](https://github.com/sislelabs/kuso/commit/a4a3d5c757b04e777f3a6907937e303f771cd2e9))
- Show the first error on failed builds, rebuild pruned commits, explain rollbacks ([17fbf7d](https://github.com/sislelabs/kuso/commit/17fbf7d236bd92da6d24075daa64e00d760590ff))
- Fold build logs into BuildKit steps and land on the failing step ([13cf5b7](https://github.com/sislelabs/kuso/commit/13cf5b73947e7603ec5a5f62406ae2ecdc912dc7))
- Keep 2000 lines of each archived build log, capped at 384 KiB ([e2d834d](https://github.com/sislelabs/kuso/commit/e2d834deb5ace13d7f35e8ffe6d2ece018d871ce))
- Preview stack frames and the introducing build on error rows ([384699f](https://github.com/sislelabs/kuso/commit/384699f57b5f0b37831043bade03919eee1be06a))
- Lay out metrics as one traffic row with a shared crosshair ([52985e6](https://github.com/sislelabs/kuso/commit/52985e63abfbb5245ab839eb5e7d6e3d80ddc739))
- Show arrival age for untimed live lines and tidy logs on phones ([475606c](https://github.com/sislelabs/kuso/commit/475606cb655a8f3b61892208e73209fd07c099d1))
- Mark live log lines that arrive without a real timestamp ([8b14be9](https://github.com/sislelabs/kuso/commit/8b14be91ed692b5995ee7a797a2321d0c07bfeca))
- Match feed title glyphs with an alternation instead of a character class ([5609ed4](https://github.com/sislelabs/kuso/commit/5609ed4cd6419ed1e72bcac2b556997018f810f0))
- Use a neutral unread badge and drop status glyphs from feed titles ([a3bda4a](https://github.com/sislelabs/kuso/commit/a3bda4a40ff396fc01b590c5e832ebb7261f3507))
- Keep secrets masked on older servers and sentence-case the data grid ([4fece56](https://github.com/sislelabs/kuso/commit/4fece56f387f1a79cb399e077a87e9f2c8eba019))
- Make each project card grid a single tab stop with arrow-key movement ([e292ab2](https://github.com/sislelabs/kuso/commit/e292ab2719a16f42e760e083da2908c60eee0069))
- Fold repeated audit rows and render reads in a neutral colour ([021888b](https://github.com/sislelabs/kuso/commit/021888ba065d9e9d7ccf1bd17a31b61e67475271))
- Use the run vocabulary for backup coverage and a distinct Health icon ([8d44835](https://github.com/sislelabs/kuso/commit/8d4483526bc9f05449b2bf15ad6541f1352fbfbc))
- Move shortcuts and theme into the account menu and label nodes at md ([24bf58f](https://github.com/sislelabs/kuso/commit/24bf58f16dc818ade2e4979f34bfa4e1cd798eaa))
- Give the addon overlay the service overlay's chrome ([9d020ac](https://github.com/sislelabs/kuso/commit/9d020ac0b07d2367f16d6a780b02526ff8a70a77))
- Serve masked addon connection info without an audit row ([13a96ab](https://github.com/sislelabs/kuso/commit/13a96ab9e4b66478cfa0d6f44f3b5b508c84467f))
- Type pod failure fields and only claim registered shortcut announcements ([8f6e450](https://github.com/sislelabs/kuso/commit/8f6e4504dcf912becac59320ef8788027e6fe806))
- Offer Deploy on never-built services and tidy create forms ([d5e51ca](https://github.com/sislelabs/kuso/commit/d5e51cab0145da7287c163cd574407a11754ad03))
- Tidy the image rollout card and the deploy target toggle ([8271620](https://github.com/sislelabs/kuso/commit/82716201a565ec7c415e127c1265622167e7eda4))
- Hand canvas shortcuts to the global help and recolour addon edges ([9008f06](https://github.com/sislelabs/kuso/commit/9008f065e934fb6b646ab09815cf5d905f5eec4e))
- Lay out a fresh canvas the same way on every load ([26d1dd1](https://github.com/sislelabs/kuso/commit/26d1dd1af292cb8456a17f9e369d3f51ab2a79fd))
- Seed the Metrics panel's CPU and memory charts from server history ([533c62f](https://github.com/sislelabs/kuso/commit/533c62f97d6b2e30571beb826cf0541bff3dc90a))
- Keep 24h of per-service CPU and memory history in memory ([2592242](https://github.com/sislelabs/kuso/commit/25922427bb2d2bdab7f8bbf95c745d11294e64f8))
- Ask before switching overlay tabs with unsaved edits ([b4caef3](https://github.com/sislelabs/kuso/commit/b4caef3eb195e92191bd44ff2e24e4d8c6df3eea))
- Preselect the project when opening the marketplace from one ([2cf1070](https://github.com/sislelabs/kuso/commit/2cf10707f54fc5e29ad767d99106d3f971f998ad))
- Show the rollout on Deployments for prebuilt-image services ([eda946f](https://github.com/sislelabs/kuso/commit/eda946f054790a0f2b12af0a67fe354bd64d37ac))
- Report why a service pod isn't ready yet ([cd5b01b](https://github.com/sislelabs/kuso/commit/cd5b01b86ef1e91689ffec500f6c3553741ee169))
- Badge canvas errors from one project summary request ([7a7e3ff](https://github.com/sislelabs/kuso/commit/7a7e3ff995d7518339afc133bbfb7f43dbaa795c))
- Offer create without deploying on add-service and new-project ([962bcfd](https://github.com/sislelabs/kuso/commit/962bcfdffd909b37f41fdf587bf3119e3e38890b))
- Let service create skip the first build ([924f600](https://github.com/sislelabs/kuso/commit/924f60069ad77fc2f549519c9e7abf58fea114fa))
- Use the shared page header on project settings ([8bee92e](https://github.com/sislelabs/kuso/commit/8bee92e72d899ed48dbf3fd8e3165f0fc84169de))
- Size the addon Fixed tag to the label scale ([70cb829](https://github.com/sislelabs/kuso/commit/70cb829ac83fe76fa8e5df5ee3ec0aebaf2231b4))
- Give small buttons and copy buttons a 40px touch target on coarse pointers ([2bff84c](https://github.com/sislelabs/kuso/commit/2bff84c0cac57298f4e9d7e3771fe1864415fd37))
- Require the token name to revoke an API token ([b35d8a4](https://github.com/sislelabs/kuso/commit/b35d8a48b0dc885dfb0caae361f0d7869eef0af8))
- Use the shared Button for welcome links, the deploy coachmark and the cell editor ([0ed5618](https://github.com/sislelabs/kuso/commit/0ed561894a126fe69fb18455f1063a08eb2b8c4a))
- Use status tokens instead of raw palette colours ([901463b](https://github.com/sislelabs/kuso/commit/901463b7ef2f5d476e2b8ba55caff712c616e4fd))
- Replace native selects with the shared Select ([e313d6b](https://github.com/sislelabs/kuso/commit/e313d6b60ce95d506558cb3c29f4dc7f1a24f550))
- Scroll long ConfirmDialog bodies inside the panel and tidy the uptime badge ([58b4e30](https://github.com/sislelabs/kuso/commit/58b4e308a8b7e241557e45c1b22773a9f29938a8))
- Move tiny tracked-out labels to the 12px sans type scale ([41e4071](https://github.com/sislelabs/kuso/commit/41e40713dcb9b5448bc3f40b2e13713fbb27fef3))
- Rework node cards into a capacity dashboard ([5a2b1f9](https://github.com/sislelabs/kuso/commit/5a2b1f9f73a6f4c1255b6fa54ba9727110848421))
- Adopt shared Switch, Segmented, CopyButton, TimeRangePicker and PageHeader ([d9211e0](https://github.com/sislelabs/kuso/commit/d9211e0a274d97207ea138cc8ae4072d4fceaafb))
- List panel and palette keys in the shortcuts help, claim the canvas handoff ([dd3a202](https://github.com/sislelabs/kuso/commit/dd3a2021e67dbc3c19a51aa5f83c3441fa5985f8))
- List exactly what a service delete removes and keeps ([d9a1653](https://github.com/sislelabs/kuso/commit/d9a1653adedbb33ed9e3947e117297c277d2504b))
- Redesign service settings as per-section cards with domain status ([2744286](https://github.com/sislelabs/kuso/commit/274428632211f70e1e9d55644f5a1bfe535b98cb))
- Rework env vars editor with raw .env mode, references and save review ([77aa770](https://github.com/sislelabs/kuso/commit/77aa770589f0586793f1ea1a15bd4b3d5d0666c9))
- Adopt the shared settings header and width on remaining pages ([50e3fd2](https://github.com/sislelabs/kuso/commit/50e3fd29e0809f8978a9aacedff23b4af17ccfd6))
- Adopt settings primitives on integration pages and resolve muted-by users ([2f7f303](https://github.com/sislelabs/kuso/commit/2f7f3033f65c1998ef7444ca702a93ed8b519c34))
- Adopt settings page and section primitives on account and cluster pages ([b5e05e1](https://github.com/sislelabs/kuso/commit/b5e05e1f5ab1f848bd82c007370013832f650e2a))
- Show the health success state once ([f9c841c](https://github.com/sislelabs/kuso/commit/f9c841c70e6780db29cf8d8e1d313fe215f6c74d))
- Render release notes as Markdown on the updates page ([f917daa](https://github.com/sislelabs/kuso/commit/f917daa1aad1af1a22ff6657c97a8a1ec3725579))
- Show usernames and avatars in the audit log instead of user ids ([c1f168d](https://github.com/sislelabs/kuso/commit/c1f168d6fadea15e5946a46845cf9de384a84fe5))
- Rebuild the users page as a responsive table with resolved invite authors ([3c3c959](https://github.com/sislelabs/kuso/commit/3c3c95938790bc467b9afcb8ab0d4863cdfd4e4d))
- Move cluster config onto settings sections with stacked fields ([8b4f0f7](https://github.com/sislelabs/kuso/commit/8b4f0f775359d76cfa985a1c43e95f6762f96c72))
- Resolve user ids to usernames via a shared user directory hook ([db9b888](https://github.com/sislelabs/kuso/commit/db9b888aa2e492fd8af55bf0b6e2fa03ad33b007))
- Rework canvas nodes, badges, legend, shortcuts and layout reset ([75db1eb](https://github.com/sislelabs/kuso/commit/75db1eb9e0ef1b0db9b266fbca540572be680ec7))
- Derive one status per service, addon and cron node ([0af4561](https://github.com/sislelabs/kuso/commit/0af4561e3f3e01f5f295ec5b588bcdd6b770bc38))
- Redesign marketplace and deploy dialog around an explicit project choice ([60cc733](https://github.com/sislelabs/kuso/commit/60cc7339f5b61bf81a663aa8e8213d6439103592))
- Polish welcome guide typography ([636e774](https://github.com/sislelabs/kuso/commit/636e7740205f82871b8a2c53126087114478a255))
- Rework projects list: search, status filter, one health status per card ([b570784](https://github.com/sislelabs/kuso/commit/b570784d5bea1bc32f6d941ccc435aa6bf7085f9))
- Lead the new-project page with importing a Git repository ([e867dd1](https://github.com/sislelabs/kuso/commit/e867dd1e387d709054d4060c39387709bbc3bbae))
- Restructure add-service into source, configure, variables and deploy steps ([a7aab62](https://github.com/sislelabs/kuso/commit/a7aab620a3c97620914bb6d4f049e5fac9fd47a3))
- Rebuild the command palette as a global, nested index ([6bf9575](https://github.com/sislelabs/kuso/commit/6bf9575356556626d76032c6f6971dbc1aeb6fa7))
- Tidy the Kubernetes events table and uptime badge ([fbadba8](https://github.com/sislelabs/kuso/commit/fbadba88f76423a26102f46293d42909c5eafae2))
- Show stack traces, history and events in the Errors tab ([96d4749](https://github.com/sislelabs/kuso/commit/96d47492d197b15b4846726d1e045e716d3120ce))
- Chart service metrics as time series with deploy markers ([9f04878](https://github.com/sislelabs/kuso/commit/9f0487810c1ca4c5d20bdc6a265ca4d979627942))
- Rebuild the logs view as one live-plus-history viewer ([cebf5d6](https://github.com/sislelabs/kuso/commit/cebf5d6472fdf7019da13c171854d19cb1dc9875))
- Stamp live log frames with kubelet timestamps ([1a3b4a0](https://github.com/sislelabs/kuso/commit/1a3b4a01692df9a7f3bd6e4ec65ea5c70f6fcc0a))
- Make overlay tabs accessible ARIA tabs with overflow and g-chords ([e1f22bb](https://github.com/sislelabs/kuso/commit/e1f22bb657f10f585c6d8284913e6f285ac220b6))
- Redesign the deployments tab around a single live deployment card ([4e95311](https://github.com/sislelabs/kuso/commit/4e953110825179f75700610f567bcc6da28c5032))
- Raise overlay text to the 12px floor and use semantic colour tokens ([16ffdf4](https://github.com/sislelabs/kuso/commit/16ffdf49ea73f1bfa212eaf9bf30c94b4efeb8f1))
- Show a Settings crumb on the settings root and fit the range picker to its content ([522098f](https://github.com/sislelabs/kuso/commit/522098f893dfeacf43f229ca4e311e6806b1557e))
- Polish sign-in, 404, error and awaiting-access pages ([9e452e4](https://github.com/sislelabs/kuso/commit/9e452e4733a184051fa156d9cf9a656674a16d76))
- Make the global chrome responsive and keyboard-first ([f2d82ac](https://github.com/sislelabs/kuso/commit/f2d82ac0c426c6419f0844c935803ebaf2e5f27e))
- Rebuild theme tokens for AA contrast and one accent hue ([35e8e74](https://github.com/sislelabs/kuso/commit/35e8e744e882aa05a4cbbb1fb69047963cbd97b2))

### ✨ Features
- Add a Resolved view, Undo and a Recurred marker to the Errors tab ([88e73c5](https://github.com/sislelabs/kuso/commit/88e73c5153e723e68099854fffc0ee8ce1f1295a))
- Add groupTitle that masks per-occurrence ids ([0cb14f4](https://github.com/sislelabs/kuso/commit/0cb14f4ba65663365f2501da32a385c895cd89f4))
- Add an endpoint that lists a service repo's branches ([cf896df](https://github.com/sislelabs/kuso/commit/cf896df36948c36f563bd64be06466df555f261e))
- Add one StatusChip for error, CVE, rolled-back, pinned and staged markers ([f7f4f44](https://github.com/sislelabs/kuso/commit/f7f4f449205135bbab07e8f870b9a9fe39880669))
- Add a rollout_failing alert kind ([3b79ec7](https://github.com/sislelabs/kuso/commit/3b79ec70bf504c91495e85be48037cd8497cedba))
- Add compact canvas density, grade the error chip and darken the light addon edge ([da297ab](https://github.com/sislelabs/kuso/commit/da297abebe3d839cb274f21391468445b2cc65f2))
- Add a Deploy image action for image services ([0661a66](https://github.com/sislelabs/kuso/commit/0661a662b0e97f2044edf2963ef1b2a69c855a1e))
- Add full-page service and addon views with a resource rail ([a9e95fb](https://github.com/sislelabs/kuso/commit/a9e95fb5ac1988921e953c4d2ea8314baac995cf))
- Add the staged-changes store, review dialog and deploy bar ([e378e6d](https://github.com/sislelabs/kuso/commit/e378e6d3974832dcc40f4f17c84df30b120fa3aa))
- Add crashloop, deploy_failed and healthcheck_failing alert kinds ([084e089](https://github.com/sislelabs/kuso/commit/084e08901d3c1363f8c76a928dd40599d466da7b))
- Add a per-service switch that pauses push deploys ([4375a4d](https://github.com/sislelabs/kuso/commit/4375a4df519033ec66c8a055023f5bf314687a45))
- Add a field-by-field diff renderer for settings revisions ([95a8aaf](https://github.com/sislelabs/kuso/commit/95a8aaff9e1bbcb4f5536b08b94c85d000cd1a10))
- Add a Deploy a container image path to the new-project page and show template logos ([e7e4ac9](https://github.com/sislelabs/kuso/commit/e7e4ac9d907f6c9e992114c027bb3106d7f937f7))
- Add a classifier that explains why a pod isn't running ([5e20143](https://github.com/sislelabs/kuso/commit/5e20143e1737b5d1f81150674fa5cc8571a5e80d))
- Add a confirmed roll-back-to-previous-build action to the command palette ([edb4776](https://github.com/sislelabs/kuso/commit/edb47764abf4f506f0b26ec307f8a030b1fc330e))
- Add a settings finder and show the deployed branch as the field value ([a53c9f0](https://github.com/sislelabs/kuso/commit/a53c9f06faa6fae8cf893c45545ac04358692f46))
- Add a sandbox seed with realistic review data ([9a0b4b5](https://github.com/sislelabs/kuso/commit/9a0b4b5b84ad50b19a7b6f587ba75453d08ec03c))
- Add a Test path button to the health-check settings ([e9713ae](https://github.com/sislelabs/kuso/commit/e9713aecbb04be004f5a680f2c5bea8a7236040d))
- Add a health-check test endpoint that probes one of the service's own pods ([8dec56a](https://github.com/sislelabs/kuso/commit/8dec56a6d161cae3700b584fcdd765949f64dd23))
- Add a service health strip for the overlay header ([9dc38ff](https://github.com/sislelabs/kuso/commit/9dc38ff528c42d67678cfe3d560b7136399f95fe))
- Add shared project facts: deploy age, primary domain and stats label ([a832b2a](https://github.com/sislelabs/kuso/commit/a832b2ae4ea18df38b3a18e82e6c3f44d2b7dedc))
- Add an app-level health rollup model across all projects ([8e0c37b](https://github.com/sislelabs/kuso/commit/8e0c37bffaf57703b40262c86efdad69223c5c17))
- Add one shared rule and wording for addon backups ([e9f50b2](https://github.com/sislelabs/kuso/commit/e9f50b231e4a5c89b614ccd8bb878aa8f74d5c09))
- Add prefilled alert-rule shortcuts to the service header menu ([6151332](https://github.com/sislelabs/kuso/commit/6151332542ef0fd58a23230096f6f0add1bd71ef))
- Add a health check card to service settings ([3160be9](https://github.com/sislelabs/kuso/commit/3160be9d578bc2e54c7a73340f87f2b290fb4f7e))
- Add describeError and toastError for human error messages ([16b3ac1](https://github.com/sislelabs/kuso/commit/16b3ac114ffebb570588a59042851712cd1b4c61))
- Add five more no-signup apps to the marketplace ([0363a31](https://github.com/sislelabs/kuso/commit/0363a3179b2b5d0735d4236141be200f41cbce7c))
- Add Healthchecks and browser-only tools to the marketplace ([459632c](https://github.com/sislelabs/kuso/commit/459632c40e3164b25cde3d8fcdb5896caeff8d6f))
- Add AI and media apps to the marketplace ([33855ea](https://github.com/sislelabs/kuso/commit/33855ea8fc2488e67e5d3937142e53cda41a7fea))
- Add developer and data tools to the marketplace ([a6b97c7](https://github.com/sislelabs/kuso/commit/a6b97c7776155f109259aafd5f387f6eefaa94ea))
- Add productivity apps to the marketplace ([db55074](https://github.com/sislelabs/kuso/commit/db5507452153e274e47e364979852f6031bd9696))
- Add comms, monitoring and analytics apps to the marketplace ([23c46ac](https://github.com/sislelabs/kuso/commit/23c46ac6ae3fb5d03516a2ddc40bbc8a29de1687))
- Add CMS and wiki apps to the marketplace ([b396e60](https://github.com/sislelabs/kuso/commit/b396e607d399187127ba5f07f1d029f57e5f42e1))
- Add content, productivity, media and ai marketplace categories ([2bdfdd8](https://github.com/sislelabs/kuso/commit/2bdfdd8f93e7aadbc42195033eb9df2e7fa92b36))
- Add Mark all read and an unread filter to the notification feed ([0d9c02c](https://github.com/sislelabs/kuso/commit/0d9c02c81eb9160f53621db7a5c2f7c3c6cc5bb1))
- Add on-demand backup runs and stored-backup downloads ([df9c28c](https://github.com/sislelabs/kuso/commit/df9c28c4aa649511045313fb60d315e159269032))
- Add a severity-scaled Callout and stop using warning for info ([2a960a6](https://github.com/sislelabs/kuso/commit/2a960a66fb4d06c822e20c896f743f2fc3240e8e))
- Add one status vocabulary and use it in the service overlay header ([355aa2b](https://github.com/sislelabs/kuso/commit/355aa2bd93800ee634c1c7eebb815ca72dd4b856))
- Add a project-wide error summary endpoint ([1bcee70](https://github.com/sislelabs/kuso/commit/1bcee704b45c2cb4e4fe473e051f821632466ebf))
- Add per-env domain DNS and TLS status endpoint ([9ccdbfc](https://github.com/sislelabs/kuso/commit/9ccdbfcaaeee240f46d5e48cfaf7cfe465085f83))
- Add raw .env parser, save diff, secret heuristic and ref autocomplete logic ([26393f6](https://github.com/sislelabs/kuso/commit/26393f6fad97e8ba9665d01af6750b1f4bcc5010))
- Add a safe Markdown renderer for release notes ([b0a4d34](https://github.com/sislelabs/kuso/commit/b0a4d340a94714adde750731a3d52c02f3c86003))
- Add settings sidebar layout and shared page/section primitives ([cf50e00](https://github.com/sislelabs/kuso/commit/cf50e00181f0ade9ebb4eb9af21ddb38f4a1d063))
- Add project list view, guided empty state and not-found page ([63ee225](https://github.com/sislelabs/kuso/commit/63ee22542ca0e9381a5da01362878492cd141d81))
- Add .env parser and shared create-service body and flow helpers ([6239c96](https://github.com/sislelabs/kuso/commit/6239c961e1923430f114dbdad9434291408fb364))
- Add log search forward cursor and error group detail endpoint ([fa3f90f](https://github.com/sislelabs/kuso/commit/fa3f90f6527b300248639f86be06e3e946ba7035))
- Add addon health strip and clearer connection and vuln summaries ([ed37ee4](https://github.com/sislelabs/kuso/commit/ed37ee4f465c39600de559f2ca8be290d93b68e1))
- Add PageHeader, PageContainer, TimeRangePicker and ErrorState ([d2c8335](https://github.com/sislelabs/kuso/commit/d2c8335372320af69bc92eb411158bbbc73b1024))
- Add design-system primitives and a single primary button style ([de5936d](https://github.com/sislelabs/kuso/commit/de5936da482d6a198fe256ddaeda18acff2be116))

### 🐛 Bug Fixes
- Fix fallthrough lint in the status mapping ([401b182](https://github.com/sislelabs/kuso/commit/401b1823ed10a431aaeb0810864dbd1ec2da0406))
- Fix mobile overflow and remaining mono prose; tidy addon settings and SQL tab ([44b560f](https://github.com/sislelabs/kuso/commit/44b560f4f1a6d9e4ac3685b6004517df42d76399))

### 🧹 Chores
- Remove unused canvas vuln badge component and helper ([cb5af52](https://github.com/sislelabs/kuso/commit/cb5af52b3171342b86ec5912bc14737ffe1adcfd))

## [0.35.0] — 2026-11-07

### Other
- Reuse the image of an identical sibling build instead of rebuilding ([51b1c75](https://github.com/sislelabs/kuso/commit/51b1c754ed3d059cf1b7f0af3e0e80fe02b7b604))

## [0.34.2] — 2026-11-07

### Other
- Show the top consumers of a node's CPU, RAM and disk ([060c9d3](https://github.com/sislelabs/kuso/commit/060c9d3f1214ee2ca79750d9e225aa72ca12c8a5))

## [0.34.1] — 2026-11-07

### Other
- Lengthen the operator's periodic resync for projects, services, envs and crons ([daa40cf](https://github.com/sislelabs/kuso/commit/daa40cf29cbd637ff5b2c8e08bd254f44c2a3fee))
- Read node disk usage from the kubelet stats endpoint ([705e1d8](https://github.com/sislelabs/kuso/commit/705e1d8069e9a7d97b29a03e776deb3f81eed7ee))

## [0.34.0] — 2026-11-07

### Other
- Default vulnerability scanning to report mode ([34bc0e6](https://github.com/sislelabs/kuso/commit/34bc0e60e812690619b0683c1a2379c2f40b7c64))
- Keep staging env-groups from reaching production ([4b860db](https://github.com/sislelabs/kuso/commit/4b860db4d7e49dd53651c00d2d05c5f8836cca2a))
- List only the project's pods for the project vulns endpoint ([3e92d41](https://github.com/sislelabs/kuso/commit/3e92d4171bbbe676358c9015a8949a7bd386b92d))
- Scan externally pushed images with the build's push credentials ([86a6fa8](https://github.com/sislelabs/kuso/commit/86a6fa85bf2dd4f93bd0cb80f9c22d0d683655df))
- Run the vuln gate before the same-repo sibling hold ([58f3d45](https://github.com/sislelabs/kuso/commit/58f3d4577a5e27d79384a14e78b4e4559c819579))
- Keep the vuln gate clock when the since annotation is lost ([45e1af9](https://github.com/sislelabs/kuso/commit/45e1af97b0e63596d2ca90a587bcca216ecc43eb))
- Fail the vuln gate open fast when the scanner is broken ([03395c9](https://github.com/sislelabs/kuso/commit/03395c95fa3dd0f34c14c83cf614036b0a5595ae))
- Baseline the first vulnerability sweep instead of alerting per owner ([af43aeb](https://github.com/sislelabs/kuso/commit/af43aebe1c864e788946b26e91ecb14d79a1b52f))
- Prune gone vuln inventory and its notified records ([9595b0e](https://github.com/sislelabs/kuso/commit/9595b0e15e734dd5312c9e6bfcdecac131a18c0b))
- Keep the last succeeded vuln scan when pruning ([d27481a](https://github.com/sislelabs/kuso/commit/d27481a61a016d68a86d79c85722367325c97e4e))
- Enforce one running vuln scan with a partial unique index ([0b1f246](https://github.com/sislelabs/kuso/commit/0b1f246c0afb9d5a0df2d5312a5e1ba06df95bc7))
- Promote immediately in report mode and explain vuln-blocked builds ([82f59fd](https://github.com/sislelabs/kuso/commit/82f59fd40a88b25b5e39da610399581a766db8a6))
- Badge canvas nodes whose live image has fixable critical CVEs ([718022d](https://github.com/sislelabs/kuso/commit/718022df80462ccd6e36265ee0d65ab409f8d2aa))
- Document vulnerability scanning in the kuso skill ([336fc61](https://github.com/sislelabs/kuso/commit/336fc61781847b1075721ca85aba1cc80f1eb2b8))
- Fail a scan whose Job stays unreadable past the runtime cap ([1c538e1](https://github.com/sislelabs/kuso/commit/1c538e197d1c1ce06e1bb6ba7ae102649815d1ee))
- Purge vulnerability policy, ignores and inventory with their project ([94a9fea](https://github.com/sislelabs/kuso/commit/94a9fea48e21f31e532ccb448019f31bcb3241cb))
- Declare the security event types beside the other build events ([3594018](https://github.com/sislelabs/kuso/commit/3594018ce38937759efa092fba16af463c93b1d4))
- Gate build promotion on the vulnerability scan verdict ([c6295c1](https://github.com/sislelabs/kuso/commit/c6295c10a0894aec7dbd20e0e2782795ee64ee05))
- Grant kuso-server pods/eviction for PDB-aware node drains (LOOP-14) ([685bf91](https://github.com/sislelabs/kuso/commit/685bf91371f35198eed56ba61bca324bf2e23ccf))

### ✨ Features
- Feat(marketplace): add obsidian-livesync template ([2bda8bb](https://github.com/sislelabs/kuso/commit/2bda8bb800059820459762b3fea57525017e175c))
- Add admin Vulnerability scanning settings page ([43ba951](https://github.com/sislelabs/kuso/commit/43ba95182dccfbb3f544bc6632bfd5477d9734a4))
- Add Vulnerabilities tab to the service and addon overlays ([82f1934](https://github.com/sislelabs/kuso/commit/82f1934857cb65946c7defb270b268cfa5b7f4ee))
- Add vulns feature module with contract types, hooks and filter logic ([9400313](https://github.com/sislelabs/kuso/commit/940031320204de596c6e4e48860dd044aee9cae6))
- Add read-only get_vulnerabilities MCP tool ([afb4e6a](https://github.com/sislelabs/kuso/commit/afb4e6acb542ae9f3730c3fc4c7924b98180c40b))
- Add kuso vulns command group ([352f6fd](https://github.com/sislelabs/kuso/commit/352f6fd2b7388d1ed301e6a3f79da564cdb81391))
- Add vulnerability-scanning API client to the CLI ([012133c](https://github.com/sislelabs/kuso/commit/012133c4576497066da1f11046ff0a698bab5e67))
- Add vulnerability HTTP API, admin settings and router wiring ([f064ef4](https://github.com/sislelabs/kuso/commit/f064ef4fd4584992dcc76a4af3b3a4201196e404))
- Add vulnscan inventory, nightly sweep and security notifications ([81c2a27](https://github.com/sislelabs/kuso/commit/81c2a27b786fbdd1e02eb1f7df415102ee8909ca))
- Add Trivy scan worker, report parsing and gate verdict logic ([107da5f](https://github.com/sislelabs/kuso/commit/107da5f8027cfc1e26c4480424e08ebb21446a11))
- Add vulnscan migration and Postgres repository ([5c840bf](https://github.com/sislelabs/kuso/commit/5c840bff8d74ec5084aee96f23ad712435708aea))
- Add vulnerability scanning spec ([5a52fd4](https://github.com/sislelabs/kuso/commit/5a52fd48b9f0f7e64f3750145e078472ee25975e))

### 🐛 Bug Fixes
- Fix(marketplace): render a prompt's default when it is left unanswered ([f7511b8](https://github.com/sislelabs/kuso/commit/f7511b8ea16daa90e7f1c738df6661d9f82b0a19))

### 📝 Docs
- Docs(kuso-yml): command replaces the image ENTRYPOINT, not CMD ([23144fd](https://github.com/sislelabs/kuso/commit/23144fd7637ae4241beccc4e0ece067d7e362dfe))

## [0.33.0] — 2026-11-04

### Other
- Pin the service-name length budget at create with a test (BUILD-06) ([485f775](https://github.com/sislelabs/kuso/commit/485f775298836384bd14e9b5069b5a652262cc60))
- Expose unresolved compose vars in the import preview response (CLI-11/12) ([0aa2cda](https://github.com/sislelabs/kuso/commit/0aa2cda65fd6551fc19252a60df9ed36cdb5d457))
- Page run logs with sinceTime so kuso run -f is lossless (CLI-06) ([06da5ee](https://github.com/sislelabs/kuso/commit/06da5ee24b264387f4f6e255933ed4ee527d1e64))
- Give web-imported Coolify services unique slugs and check repo on 409 (CLI-01) ([3a1a389](https://github.com/sislelabs/kuso/commit/3a1a3891d32db834b5ed596b6a93788c97be44cb))
- Return [] instead of null columns from the SQL runner (WEB-17) ([382a6f5](https://github.com/sislelabs/kuso/commit/382a6f51e9d273ebf20da4d2c33e4e06e246adc2))
- Store incident PR links only for https://github.com/ URLs (WEB-22) ([38b15fa](https://github.com/sislelabs/kuso/commit/38b15fac2fc84d34b51823dfcc1149986c6b9704))
- Reject a masked drain header value under a new name (WEB-18) ([1faec89](https://github.com/sislelabs/kuso/commit/1faec8937fc18715d88f28679a0c3f7dfac10e0e))
- Require typed confirmation for sibling-addon restores (WEB-03) ([55a9564](https://github.com/sislelabs/kuso/commit/55a9564abb416ffec6e04d62c9d54c6c35468f9a))
- Refresh CRD schema goldens for widened cron secretRef and addon passwordSecret doc ([33f1f58](https://github.com/sislelabs/kuso/commit/33f1f58ee48eafac86de1c5847086d088c4d981e))
- Keep the full redpanda tag as the addon version in compose import (CLI-22) ([3eba2c6](https://github.com/sislelabs/kuso/commit/3eba2c618a08c9d1fd32543ab0c7fb8788595bc5))
- Document the real MCP confirm contract and compose apply gates (CLI-24) ([caea148](https://github.com/sislelabs/kuso/commit/caea14817646d23729a486afcdf3840ba7cbfabc))
- Send the localhost vhost Host header on WebSocket dials (CLI-16) ([51b77f1](https://github.com/sislelabs/kuso/commit/51b77f1dd518cc718f8fc86634782d99143dc61e))
- Make MCP manage_addon delete take the typed name from the caller (CLI-04) ([f2c8b04](https://github.com/sislelabs/kuso/commit/f2c8b047eed33c40d0cba654dd73e5ef062e9a72))
- Decode kuso.yml with yaml.v3 for the MCP apply prune gate (CLI-03) ([14cb37a](https://github.com/sislelabs/kuso/commit/14cb37a069580fc2449dae94f5ec3220143e9e3d))
- Write spec export and compose import files owner-only (CLI-19) ([79fb24c](https://github.com/sislelabs/kuso/commit/79fb24ce0bbfa099875069e7210ef836543ef3f2))
- Resolve compose defaults and gate unresolved or pass-through env (CLI-11, CLI-12) ([89a39ab](https://github.com/sislelabs/kuso/commit/89a39abd3c638acef8d916c1302f1c1c71a0a684))
- Refuse UDP ports and flag host-IP bindings in compose import (CLI-21) ([7f82f20](https://github.com/sislelabs/kuso/commit/7f82f20fada9bd0631ec6d3a1b2e1714ebbfc728))
- Dedupe compose volume slugs and flag volumes shared across services (CLI-14) ([5fdf020](https://github.com/sislelabs/kuso/commit/5fdf02024a223609d693079eb3944ff993956cc9))
- Keep custom-built datastores as services and flag dropped addon config (CLI-13) ([01b0f8b](https://github.com/sislelabs/kuso/commit/01b0f8bfc450e32c110e46bb97f53aaa59de8ee4))
- Map compose entrypoint+command onto kuso command, flag bare command (CLI-02) ([53064a4](https://github.com/sislelabs/kuso/commit/53064a481f23807d28ec6b059179d1d27c5d612b))
- Import compose mysql, mongodb, valkey and rabbitmq as managed addons (CLI-20) ([41f7a81](https://github.com/sislelabs/kuso/commit/41f7a817589723e22c70240b258c3eafdcedf636))
- Stop the compose import endpoint reading server files (CLI-08) ([e3c4522](https://github.com/sislelabs/kuso/commit/e3c45223cf244c8672e223014d49817f917729f9))
- Dedupe compose service slugs against names already handed out (CLI-07) ([d289207](https://github.com/sislelabs/kuso/commit/d2892072f776409ded80d25812f75d52c41acfc7))
- Keep printing kuso run -f logs past the 500-line tail (CLI-06) ([faddeee](https://github.com/sislelabs/kuso/commit/faddeee7cec5e13f5dde7208dd59e86bb635fe6e))
- Path-escape project and service in log request paths (CLI-18) ([b4b0fec](https://github.com/sislelabs/kuso/commit/b4b0fecf1caf6d918431ec4a2af214cc24d0d3f4))
- Stream backup downloads to disk without the API timeout (CLI-05) ([764e1e4](https://github.com/sislelabs/kuso/commit/764e1e4a608971c1cc2aa63d2f8571098af1ee99))
- Build a fresh resty request per API call (CLI-17) ([8139f53](https://github.com/sislelabs/kuso/commit/8139f53d821a2dabdeb1ee72358ffb389d43ee6a))
- Match localhost dev rewrite on exact hostname (CLI-16) ([7374e76](https://github.com/sislelabs/kuso/commit/7374e762b5a5f62c3f1ac71a11bf95c9e3a33678))
- Stop Coolify apps sharing a kuso service; fail unmapped items (CLI-01, CLI-10) ([4156007](https://github.com/sislelabs/kuso/commit/41560074b75f4b4e66ffd410722818562b12bf5f))
- Warn when the Coolify token would be sent over plain http (CLI-23) ([7f5fc93](https://github.com/sislelabs/kuso/commit/7f5fc9389669b873cc855c2f5923cc59826a27f2))
- Write the Coolify migration report owner-only (CLI-19) ([5b116cb](https://github.com/sislelabs/kuso/commit/5b116cb2886eeb7ae17af9b0277dab38a3c67978))
- Single-quote the source URL in Coolify data-migration scripts (CLI-09) ([2096f06](https://github.com/sislelabs/kuso/commit/2096f0699646eb1bf075f2da0752b68ef6e4b707))
- Migrate Coolify mysql, mongodb and clickhouse databases as addons (CLI-20) ([a823f99](https://github.com/sislelabs/kuso/commit/a823f99b61eabd589905bb620d67cb988e8d938c))
- Take the container side of a Coolify host:container port (CLI-22) ([a41896c](https://github.com/sislelabs/kuso/commit/a41896c2501384f7d24dc2c75200a7082eb07698))
- Dedupe Coolify project slugs against names already handed out (CLI-07) ([6b6181b](https://github.com/sislelabs/kuso/commit/6b6181ba164558ab368a40d4a5cd1c7fd8b3f9d2))
- Hide secret-bearing fields on admin settings by default (WEB-24) ([7633b3b](https://github.com/sislelabs/kuso/commit/7633b3b3c4fa37475cb8271a498a6ffd66466646))
- Only link incident PRs that point at github.com over https (WEB-22) ([7c8e5e8](https://github.com/sislelabs/kuso/commit/7c8e5e854d5f8a7ada6b4bc06e28dbb63930349f))
- Let UI-created services follow the project default branch (WEB-21) ([b643eea](https://github.com/sislelabs/kuso/commit/b643eeae188717dde8b203781eee8eca1ba0b05c))
- Derive valid onboarding project names from repo names (WEB-20) ([0ef6396](https://github.com/sislelabs/kuso/commit/0ef63960ac1504bd38648811726eac329856991e))
- Handle null columns from no-result SQL statements (WEB-17) ([f328424](https://github.com/sislelabs/kuso/commit/f328424154fe87778a599b6436b594d8f45ff9a8))
- Only reverse cluster-DNS literals the server itself produced (WEB-16) ([18a2586](https://github.com/sislelabs/kuso/commit/18a2586931eda5c6877bfa6398024b37676475ee))
- Use console theme tokens instead of hardcoded hex (WEB-25) ([a7ab7c4](https://github.com/sislelabs/kuso/commit/a7ab7c4da8ca745ae177fe9d5f2cff40ff1ae906))
- Validate and encode the reviewer token, and drop the session cookie (WEB-15) ([919de1f](https://github.com/sislelabs/kuso/commit/919de1f1a324cf7e66a93ec06384d7226f6da8d3))
- Rebase subscription toggles on a fresh read (WEB-14) ([1592eb3](https://github.com/sislelabs/kuso/commit/1592eb3c08f71f744806a6742f56d8be1482cc6d))
- Pin addon data grid rows to their primary key (WEB-13) ([f4c2cda](https://github.com/sislelabs/kuso/commit/f4c2cda3b09f65a9a032a29773d7d80fd507381f))
- Keep a stale project settings form from reverting a config apply (WEB-12) ([53e5caf](https://github.com/sislelabs/kuso/commit/53e5caf74411ba3c2b65038ae0254fda8f6c1a94))
- Confirm invite revoke and require email on user create (WEB-23) ([4f9376d](https://github.com/sislelabs/kuso/commit/4f9376db4e09bffa8fe52caf72e23719165192dc))
- Mask drain URL credentials and refuse renamed masked headers (WEB-10, WEB-18) ([65f86ed](https://github.com/sislelabs/kuso/commit/65f86ed929f101756e2ca5fae41a5829c6643a89))
- Disable settings save after a failed load (WEB-09) ([e32cbcf](https://github.com/sislelabs/kuso/commit/e32cbcfd0b0d449304b32db32425dae47a68c0da))
- Hold the post-upgrade auto-reload while edits are unsaved (WEB-07) ([094e23e](https://github.com/sislelabs/kuso/commit/094e23e2e1a4f95beaafe6ddf08b5f8fc65f7633))
- Stop treating /projects/new as a project called new (WEB-08) ([308fb0c](https://github.com/sislelabs/kuso/commit/308fb0c266d03fb8aa4ecb00651c08cfcf007a59))
- Invalidate project queries after a canvas delete (WEB-06) ([2601203](https://github.com/sislelabs/kuso/commit/2601203dca87e4ac9a52b510faac2ffc193e4711))
- Mask addon connection values by default (WEB-04) ([adf2c73](https://github.com/sislelabs/kuso/commit/adf2c7347746e8e53bb0f57bcb87232e1d5af715))
- Require typed confirmation for sibling-addon restores (WEB-03) ([49dab6d](https://github.com/sislelabs/kuso/commit/49dab6d833dd78d6047e50d752a7424f83f4bbe6))
- Only send changed env vars from the env editor (WEB-02) ([1fe88f1](https://github.com/sislelabs/kuso/commit/1fe88f197267f9bf568fe4f5b3072bf529588b1d))
- Stop the addon overlay settings tab render loop (WEB-01) ([b580749](https://github.com/sislelabs/kuso/commit/b580749dfed7f2d933a881ed504febbc411fcd3e))
- Prune stale env hints and old dead-letter outbox rows (LOOP-25, LOOP-26) ([ffe33e0](https://github.com/sislelabs/kuso/commit/ffe33e0a7708b8aa3768d8c70c199a6e7cc96d4c))
- Refuse to keep masked drain credentials when the host changes (LOOP-23) ([831608e](https://github.com/sislelabs/kuso/commit/831608efa89e6684acbe333aa6bfb89c1c8b564a))
- Run the shared pod-metrics fetch on its own context (LOOP-22) ([ea2d775](https://github.com/sislelabs/kuso/commit/ea2d775cba3cb15f3238cc060dd36b3b0baa46f2))
- Reattach the live env log tail after a container restart (LOOP-21) ([fcfa706](https://github.com/sislelabs/kuso/commit/fcfa706c485d4bcd9109e2fa0fc44cfd9d2ace37))
- Ignore a previous lease tenure's late cleanup (LOOP-20) ([a86628a](https://github.com/sislelabs/kuso/commit/a86628a29384b095838140c7b6457dd4298a6e9e))
- Fit kuso-server shutdown inside the termination grace period (LOOP-19) ([2d39710](https://github.com/sislelabs/kuso/commit/2d39710fb673fb66a2a8d4d5107397cc1908d112))
- Block CGNAT and other special-purpose ranges in the SSRF guard (LOOP-18) ([d20a6e3](https://github.com/sislelabs/kuso/commit/d20a6e3ce6d501f590d20e5eda1b03b35cbdb516))
- Persist node-join SSH host-key pins in a Secret (LOOP-17) ([5e8e359](https://github.com/sislelabs/kuso/commit/5e8e359e8702a9c2cbc6bcd77e67aa90d7403a68))
- Send the SPA security headers on direct .html requests (LOOP-16) ([c58bbe1](https://github.com/sislelabs/kuso/commit/c58bbe15248b27b78750d7b288bf7f9009071a30))
- Hold nodewatch pages during host-patch reboots (LOOP-15) ([19a691d](https://github.com/sislelabs/kuso/commit/19a691dab2f9903c352a5cb94724aa8882b9fb47))
- Drain removed nodes through the Eviction API (LOOP-14) ([4197bda](https://github.com/sislelabs/kuso/commit/4197bda2d029c7a056d1c47d0097c565e265af9c))
- Only auto-orphan-recreate on an explicit volumeClaimTemplates error (LOOP-13) ([f6f68d6](https://github.com/sislelabs/kuso/commit/f6f68d684f3d16fd5d641a9d37975cf9a92cbc77))
- Recover panics in per-rule, per-probe and per-env workers (LOOP-11) ([7a137e1](https://github.com/sislelabs/kuso/commit/7a137e1b1f624c0c3215d3f0025e1aaf7bfcabae))
- Give cluster-scoped alerts their own incident dedup key (LOOP-12) ([dac16a8](https://github.com/sislelabs/kuso/commit/dac16a8a295870e967462fc5f0d85a910aed3f11))
- Serialize reboot-applies and make the drain wait or fail (LOOP-10) ([f73a267](https://github.com/sislelabs/kuso/commit/f73a26700c3feb84498a18f2fd30280f439ec370))
- Return the newest 200 kube events, not the first page (LOOP-09) ([aa9ecc1](https://github.com/sislelabs/kuso/commit/aa9ecc1783c5dfeb1b91f754f3a578d488ebc52d))
- Prefer a k3s agent token for joining nodes (LOOP-08) ([23a375e](https://github.com/sislelabs/kuso/commit/23a375ee50cdd209ff1a37ee5b066dcf55f806eb))
- Truncate error lines on rune boundaries (LOOP-07) ([c8046b5](https://github.com/sislelabs/kuso/commit/c8046b50cf4bc5de46c031d89c5739561d5f6bd0))
- Truncate over-long log lines instead of ending the stream (LOOP-06) ([5fbcd2b](https://github.com/sislelabs/kuso/commit/5fbcd2bfa491520f7d8a13bddfc0a0d4014a9e78))
- Stop idle incidents from holding agent slots (LOOP-05) ([760d4df](https://github.com/sislelabs/kuso/commit/760d4dfeaae1b72b03b37b787e87421ec5eff9ac))
- Run the incident hook on whichever replica emitted the event (LOOP-04) ([1bae0ba](https://github.com/sislelabs/kuso/commit/1bae0ba756d2280c31905314d42d22db03b17445))
- Report stale singleton loops in readyz without de-readying (LOOP-03) ([094a96c](https://github.com/sislelabs/kuso/commit/094a96cc76585e6259be6f7ccc1c7e987bb7ae65))
- Keep a failed host-patch apply reported as failed (LOOP-02) ([2371515](https://github.com/sislelabs/kuso/commit/237151525ab43e17ee1081358ea967ed2348ccbe))
- Ignore alert recoveries in the incident hook (LOOP-01) ([4f994ad](https://github.com/sislelabs/kuso/commit/4f994ad577a1f6089d07e2aaeef3b09d13b6c234))
- Drop Prometheus lifecycle API (OPS-02, partial) ([8dc0fa7](https://github.com/sislelabs/kuso/commit/8dc0fa71bbe8d45eb2549c5ee5767bdcd7a66b93))
- Document that addon passwordSecret is postgres-only (OPS-20) ([c736d16](https://github.com/sislelabs/kuso/commit/c736d16b71f02b4be229bbd6d9100fe984981473))
- Render project quota only into the project's own namespace (OPS-19) ([da77399](https://github.com/sislelabs/kuso/commit/da77399493c932f4101d9cc03aaf44f7c0f7a6a6))
- Guard DB migrations against breaking the previous release (OPS-18) ([63f6555](https://github.com/sislelabs/kuso/commit/63f65558a773bfeb5db3742a7f425c18b64d5481))
- Pin upstream versions a fresh install pulls (OPS-10) ([70d3a9a](https://github.com/sislelabs/kuso/commit/70d3a9a311fafea2f20c83650ab9cc7c065ba50a))
- Narrow kuso-server RBAC to what it writes (OPS-08) ([ce5e355](https://github.com/sislelabs/kuso/commit/ce5e355cb0b662408ab354960625543f5336c625))
- Harden the kuso-server container securityContext (OPS-15) ([56bcdc7](https://github.com/sislelabs/kuso/commit/56bcdc7bea72ab978ccc1c7a4464c09612973021))
- Honour spec.registry in the buildkit push (OPS-14) ([94ae17f](https://github.com/sislelabs/kuso/commit/94ae17fbced1cae1824ccace78d2b080894bedb3))
- Stop calling nodes/proxy after the first Forbidden (OPS-12) ([c5466cb](https://github.com/sislelabs/kuso/commit/c5466cb121005d7bcc484ca2e0cbd59ce2be9983))
- Accept shared secrets for cron onFailure signing keys in the CRD (OPS-11) ([0ca6148](https://github.com/sislelabs/kuso/commit/0ca61488fd15ec58c4aed1efafb73dd3d402cc52))
- Catch more CRD tightening classes in crd-guard (OPS-09) ([2a7c75d](https://github.com/sislelabs/kuso/commit/2a7c75db69625b37cd530c05ead13eda0a103022))
- Harden release.json: digests, key check, breaking override, RBAC bundle (OPS-03, OPS-06, OPS-07, OPS-13) ([b8f5741](https://github.com/sislelabs/kuso/commit/b8f5741121ab1adf6db0ba2f9c7f2ee91e7503fb))
- Verify CLI checksums and fix the source-build fallback (OPS-17) ([8c3814c](https://github.com/sislelabs/kuso/commit/8c3814c645cec34a271c24000d3879a1f76ecd0e))
- Make updater Jobs always terminate with a status (OPS-04, OPS-05) ([78acc6e](https://github.com/sislelabs/kuso/commit/78acc6eeab8a9956c169186eee90aaac9860f043))
- Keep the installed CRDs on a pinned downgrade (OPS-01) ([88cf7f3](https://github.com/sislelabs/kuso/commit/88cf7f3888ad7ef5b62d5a35a8306be7206ac89f))
- Default empty component images on the latest update path (OPS-16) ([dcb8097](https://github.com/sislelabs/kuso/commit/dcb80974c99c94e6cb16a400fec97915408f6108))
- Reset securityContext when kuso.yaml omits it (LIFE-14) ([e5107d2](https://github.com/sislelabs/kuso/commit/e5107d2e11b83195cea8e52c1fe3c85c831c4f06))
- Match only this env's activator mirror in the sleep routing guard (LIFE-13) ([64b037f](https://github.com/sislelabs/kuso/commit/64b037fbf127f1dd0d70ca93c430af4159b3c59e))
- Refuse a preview sync when the parent service GET fails (LIFE-12) ([6b37c67](https://github.com/sislelabs/kuso/commit/6b37c670fcbce9987e868cabfd95217ab62f0d03))
- List envs live before the DeleteService cascade (LIFE-11) ([fd0cf75](https://github.com/sislelabs/kuso/commit/fd0cf75e0adb3871508e43c3706d2cd1ba115fca))
- Clean an env-group clone's env-scoped Secret on delete (LIFE-10) ([1224fa6](https://github.com/sislelabs/kuso/commit/1224fa6dfad36716934f02b1e6040860eb319205))
- Stop reporting degraded and scaled-to-zero envs as active (LIFE-09) ([c63efb9](https://github.com/sislelabs/kuso/commit/c63efb937b87441a1a11eeae1d10d75c7be7a83c))
- Warn when a new env's rescoped service URLs have no target yet (LIFE-04) ([6b62bb1](https://github.com/sislelabs/kuso/commit/6b62bb1ffa45b7c45e6cbaafdf1afa4eeb682fdb))
- Move every generated env host on a baseDomain change (LIFE-05) ([af828d7](https://github.com/sislelabs/kuso/commit/af828d7b4c11cb3881431796b30953b47feb38cd))
- Reserve the control-plane host and check host claims cluster-wide (LIFE-02, LIFE-06, LIFE-07) ([ed8e1d0](https://github.com/sislelabs/kuso/commit/ed8e1d0e5647deb1736f09302dd2d6f9cde88e84))
- Cache activator endpoint readiness per env (LIFE-03) ([3d85f76](https://github.com/sislelabs/kuso/commit/3d85f76801c23be9035b022acea77538be0e9937))
- Cap the activator's dial-retry loop at the hold budget (LIFE-08) ([e85fcf2](https://github.com/sislelabs/kuso/commit/e85fcf22960a9b63260b78011be6c34b28499328))
- Make wake scale up only a Deployment at 0 replicas (LIFE-01) ([37d76fb](https://github.com/sislelabs/kuso/commit/37d76fbded34c3665a55cd7e640e09dceb04b1e7))
- Run Add's leftover-data preflight for env-group addon clones (DATA-10) ([cc371a3](https://github.com/sislelabs/kuso/commit/cc371a36992ae2579fe059192e4b4f7329577a57))
- List and restore instance-shared tenants' per-database backups (DATA-06) ([1e83c16](https://github.com/sislelabs/kuso/commit/1e83c165cf23133d0ba06f065ad32d399247e656))
- Snapshot addons referenced by secretKeyRef before deploy (DATA-05) ([1fee577](https://github.com/sislelabs/kuso/commit/1fee5775355b72e0cc7c6f87453df9e371ed05a8))
- Restore, snapshot and download external Postgres through its DSN (DATA-07) ([2d2035e](https://github.com/sislelabs/kuso/commit/2d2035e799c1db82200a5297d5f1739654bf6c01))
- Refuse restore for kinds without an automated restore (DATA-12) ([bf9ee05](https://github.com/sislelabs/kuso/commit/bf9ee0529ec6ad47d43c7742f5274b250db4a998))
- Refuse to adopt a non-clone addon at the clone name; pipefail the seed (DATA-09, DATA-11) ([5591245](https://github.com/sislelabs/kuso/commit/55912459601efddf3c9a1267b47176ef083880ef))
- Resolve instance addon databases the way Add named them; keep the password on re-provision (DATA-02, DATA-14) ([d2556dd](https://github.com/sislelabs/kuso/commit/d2556ddbc98bf2de17e5738c9af200dad1e3baed))
- Withhold uncloned production addon conns from PR previews (DATA-03) ([130a898](https://github.com/sislelabs/kuso/commit/130a898b9277fd511aaf1d4880c9f56c64e4c035))
- Withhold uncloned production conns from isolated envs on service propagation (DATA-03, DATA-04) ([b6b91c3](https://github.com/sislelabs/kuso/commit/b6b91c3582a534e56b32128750c0b36141d73d90))
- Serialise addon env refresh per project and read addons live (DATA-13) ([46610ac](https://github.com/sislelabs/kuso/commit/46610ac600c2e6956dcb7b364de4f934511c5dd0))
- Clear env subscription mirrors on addon delete and filter refresh by the service (DATA-08) ([d5b841a](https://github.com/sislelabs/kuso/commit/d5b841a72eda59bf00ec86a60d271aba291d4520))
- Keep production secrets and conns off previews in addon env refresh (DATA-01, DATA-03, DATA-04) ([51456ee](https://github.com/sislelabs/kuso/commit/51456eed9c2f6df14d252b80b30f2e33cc683f77))
- Use a unique delivery id in the dedup check test (BUILD-02) ([4a23795](https://github.com/sislelabs/kuso/commit/4a23795e94642f450372d21ac18d05f1bfd037bf))
- Test that the webhook dedup check does not record the delivery (BUILD-02) ([1a658a2](https://github.com/sislelabs/kuso/commit/1a658a22184a5ec3d9389ed7b5211cd53f06a438))
- Fetch a preview's PR head ref when its branch or SHA is not in the base repo (BUILD-12) ([571ffc3](https://github.com/sislelabs/kuso/commit/571ffc301dc81249c3c08c328d6b134d2c4cbb45))
- Keep dry-run builds out of the image retention window (BUILD-11) ([e07a064](https://github.com/sislelabs/kuso/commit/e07a064dbc621f6cb2108af4285ecfd6dcc7e813))
- Say when a succeeded build was not deployed anywhere (BUILD-10) ([b890cf4](https://github.com/sislelabs/kuso/commit/b890cf439135e575aea680b7807ddc5ef7558c84))
- Order builds by a sub-second trigger stamp (BUILD-09) ([1706460](https://github.com/sislelabs/kuso/commit/17064607957d0d7913c2711cac4973aa11f499d4))
- Re-read the build before stamping it running (BUILD-08) ([359bd90](https://github.com/sislelabs/kuso/commit/359bd90417a262b11765103df0fcb0c8efe693c3))
- Let a running release hook finish when its build is cancelled (BUILD-07) ([d40fca9](https://github.com/sislelabs/kuso/commit/d40fca9986bc658230dcaafe347fd31bf3c0fcea))
- Select and stamp build service labels with one clamp (BUILD-06, BUILD-13) ([ed2a70b](https://github.com/sislelabs/kuso/commit/ed2a70b2732d4c3fcb2dc3075973c691205189a2))
- Bound promotion retries and never recreate a succeeded build's Job (BUILD-04) ([219393d](https://github.com/sislelabs/kuso/commit/219393d9855a57f5c40022dd2db27c0314c1df4a))
- Scope atomic promotion waves by preview PR as well as branch (BUILD-03) ([70974fc](https://github.com/sislelabs/kuso/commit/70974fc4ca6922d543952933f822a32b59382f6f))
- Record webhook deliveries for dedup only after dispatch succeeds (BUILD-02) ([909885c](https://github.com/sislelabs/kuso/commit/909885c543ae65fb004edf16559edf18527a97ee))
- Ignore unmarked push builds when serving a PR preview (BUILD-01) ([542d509](https://github.com/sislelabs/kuso/commit/542d5095b43609894ec16284a77ebea4ad3efb80))
- Limit project-scoped editors to repos the project already uses (AUTHZ-01) ([45b5c0f](https://github.com/sislelabs/kuso/commit/45b5c0f59f0d63926ac57c8c5b4ff802417cde0f))
- Stop re-created project names inheriting the old project's data and history (AUTHZ-04) ([54f9e0b](https://github.com/sislelabs/kuso/commit/54f9e0b5eb96cb61a1ee711eb7ead1395daa6165))
- Require project admin to move an addon's backup bucket (AUTHZ-02) ([829fbfb](https://github.com/sislelabs/kuso/commit/829fbfbc7418144b8cc67a45472ae5262ace6c75))
- Keep pending sign-ups off repo probes, status, and token minting (AUTHZ-05) ([de83641](https://github.com/sislelabs/kuso/commit/de83641f0b03a7df5269899e2cccf3dc7962a029))
- Confine proxied addon console cookies and sandbox its data documents (AUTHZ-03) ([e3fb022](https://github.com/sislelabs/kuso/commit/e3fb02237eacdea664d4e73136993126608539f5))
- Apply the deployed-branch filter to deploy-hook ?branch= (AUTHZ-08) ([94bc670](https://github.com/sislelabs/kuso/commit/94bc67082ae6e155fb318e91477daa713ab252cb))
- Use strict env ownership check when listing service pods (AUTHZ-07) ([fbba23a](https://github.com/sislelabs/kuso/commit/fbba23ac373a8eae44a00f3262a2d19692ff4f44))
- Scope grant removal to the URL project (AUTHZ-06) ([a1527e4](https://github.com/sislelabs/kuso/commit/a1527e44ddae21beb7cc6cbff510e6d694db7fde))

### ✨ Features
- Add an optional expected-list precondition to subscription PUTs (WEB-14) ([8877057](https://github.com/sislelabs/kuso/commit/8877057feea9c725edc53e35c85ccf3abed22956))
- Add a timestamp-bound drain signature header (LOOP-24) ([541d7f8](https://github.com/sislelabs/kuso/commit/541d7f8aa72ed0ab5d9def6c71f4d61f18aa7a8f))

### 🐛 Bug Fixes
- Fix the --allow-unresolved-env help text placeholder (CLI-11) ([670a1fb](https://github.com/sislelabs/kuso/commit/670a1fbbc7dd5ac12ffe00e51cc5be8fa8184916))
- Fix false token-redeemed toast and stale SSH validation in node join (WEB-11, WEB-23) ([e316a9e](https://github.com/sislelabs/kuso/commit/e316a9ec752487b8502e9b7480fe83c6e4abcf68))
- Fix addon deep-links and stop closed overlays reopening (WEB-05, WEB-19) ([bb9dfb6](https://github.com/sislelabs/kuso/commit/bb9dfb6fd2ea3a76578a5fd90906be8c78e41639))
- Fix the SetEventHook comment after the leader gate removal (LOOP-04) ([ecf5173](https://github.com/sislelabs/kuso/commit/ecf5173122de7442388d76cf9a4e859dfcc5bb0b))

### 🧹 Chores
- Remove the stored token on remote delete and add kuso logout (CLI-15) ([c9932fa](https://github.com/sislelabs/kuso/commit/c9932fa1d194680ef580c41b6ce30ecf6813a3ac))

## [0.32.4] — 2026-11-03

### Other
- Sync embedded install-cli.sh with hack/install-cli.sh ([77cee34](https://github.com/sislelabs/kuso/commit/77cee34ed3016f8e755acccfb5f17f2dd7327c7c))
- Stop the apply-updates drain from evicting its own pod ([99169ba](https://github.com/sislelabs/kuso/commit/99169ba9aff484d9317272de2f81715e380e4d36))

## [0.32.3] — 2026-10-25

### Other
- Bring the web UI to parity with the CLI ([33f544e](https://github.com/sislelabs/kuso/commit/33f544ed12889df0ca3c4d8e2ace6fe3c2d0cc2f))
- Return 404 for unknown env-group services and allow any-env audit lookups ([ccf3830](https://github.com/sislelabs/kuso/commit/ccf383035c3ec4e8010144524c183a6ae64a085c))
- Bring the CLI to parity with the web UI ([6b5a28c](https://github.com/sislelabs/kuso/commit/6b5a28ca619f658890360f8961633e69a8a100d0))
- Publish Windows CLI binaries and detect Git Bash in install-cli.sh ([0243587](https://github.com/sislelabs/kuso/commit/0243587953dc650e0041a0eec1d447b484051698))

## [0.32.2] — 2026-10-24

### 🐛 Bug Fixes
- Fix GitHub App manifest and single-node buildkitd scheduling ([bfa1e90](https://github.com/sislelabs/kuso/commit/bfa1e90ee3965d7f404985a4b5504e1be723b3a5))

## [0.32.1] — 2026-10-22

### Other
- Detect .NET projects and build them with buildpacks ([a357784](https://github.com/sislelabs/kuso/commit/a35778486f17cd97b6bc4cbc91398442ffaa779b))

## [0.32.0] — 2026-10-15

### Other
- Clear git env before the pre-push hook runs Go tests ([b08b9c3](https://github.com/sislelabs/kuso/commit/b08b9c340e1e192909e958e4e10e6db00d5a952d))
- Trust X-Forwarded-For only from the Traefik ingress pods ([4b4046f](https://github.com/sislelabs/kuso/commit/4b4046fc3f62f6a3517fcdfb49210d1da0c456da))
- Scope kuso-server RBAC, isolate the activator and verify release bundles ([7f5d693](https://github.com/sislelabs/kuso/commit/7f5d6933a1422697db0b425bdcd5838bd02aca3d))
- Keep production credentials and images out of non-production envs ([58e2422](https://github.com/sislelabs/kuso/commit/58e242257a3eca67d2672559eef115aee10f51cb))
- Stop one client IP locking out logins and stop leaking JWTs to addon UIs ([6c3a8a8](https://github.com/sislelabs/kuso/commit/6c3a8a8df9fd067c7f763ccc80381192cb406191))
- Keep fresh log lines on prune and stop one long line failing a batch ([5117499](https://github.com/sislelabs/kuso/commit/51174997f6f9ca8a17eef5d1effeef7933c5a15d))

### 🐛 Bug Fixes
- Fix backup retention, sibling restores and instance PG connection setup ([36ba6fb](https://github.com/sislelabs/kuso/commit/36ba6fb615f0f7988bd5494e35eb44062a361828))
- Fix cancel, rollback, image sweep and clone gaps in the build pipeline ([af79695](https://github.com/sislelabs/kuso/commit/af79695c96621b6860b6185f16088e155e34c418))

## [0.31.0] — 2026-10-08

### Other
- Stop one app's load from taking down the shared ingress ([d727275](https://github.com/sislelabs/kuso/commit/d727275f4f098bf2d364dcb6b26cbb017e0f1c78))

## [0.30.0] — 2026-10-08

### Other
- Make autoscaling speed configurable per service ([b4bcc7b](https://github.com/sislelabs/kuso/commit/b4bcc7bed8dc1111b480b938c408cb437f3e2b99))

## [0.29.0] — 2026-10-08

### Other
- Sweep orphaned registry repos and keep audit rows without a user ([7304eab](https://github.com/sislelabs/kuso/commit/7304eabe0da58cfb4f7b84d23d4cd9958a4fb25a))
- Clear notifications without a confirmation step ([984a88f](https://github.com/sislelabs/kuso/commit/984a88f4dc859b1188a4ffda23af7b002d48dda8))
- Run the sandbox on port 80 and restart pods on a new image ([66eacda](https://github.com/sislelabs/kuso/commit/66eacda4c1caf9606ba5534ada943ecf01a4f89e))
- Print http links for hosts served without TLS ([843b805](https://github.com/sislelabs/kuso/commit/843b8053b40abc651dbec5a1f83fd248723198f2))
- Deploy GitHub repos without a GitHub App ([5e105ca](https://github.com/sislelabs/kuso/commit/5e105ca535fbf6d68e8f7baf67e58eadb67acbe8))
- Allow the GitHub App manifest form through the CSP ([e430ab2](https://github.com/sislelabs/kuso/commit/e430ab24e56f1968a3f4187826e290cfa2544e16))

### ✨ Features
- Add a Docker sandbox for end-to-end testing ([5904710](https://github.com/sislelabs/kuso/commit/590471068c43574fa13771d246e73dffe703237b))

### 🐛 Bug Fixes
- Fix findings from the 2026-10-07 platform review ([f5a5b5d](https://github.com/sislelabs/kuso/commit/f5a5b5dc1aec5f7b2a97e47de89bd7215c7a03d2))

## [0.28.2] — 2026-10-03

### Other
- Reject malformed refs and allow rebuilding an already-built commit ([c321bf9](https://github.com/sislelabs/kuso/commit/c321bf9e6056fadb8685b39669fa47fbd772bb27))

## [0.28.1] — 2026-10-03

### 🐛 Bug Fixes
- Fix deploy lifecycle defects found by the e2e run ([da57383](https://github.com/sislelabs/kuso/commit/da57383e769b29d22bf35e4b833490800f33be61))

## [0.28.0] — 2026-10-03

### ✨ Features
- Add uptime checks with Discord down and recovered alerts ([e59c565](https://github.com/sislelabs/kuso/commit/e59c5654e61a73fd7865a2c140c3dc37a1269761))

## [0.27.8] — 2026-10-01

### Other
- Clone build maps before handing a build to the detached promoter ([85cbeda](https://github.com/sislelabs/kuso/commit/85cbeda27ab24c17c3243593723dbf187ccce5b5))
- Guard charts against null blocks and tighten CLI and MCP output ([92f1ff4](https://github.com/sislelabs/kuso/commit/92f1ff4d1babe5974ac538ed08b066e615dd3285))
- Show query failures and fix small contract bugs in the web UI ([2db576f](https://github.com/sislelabs/kuso/commit/2db576fcdb8e2023ca06fc519c9d464a5cdea218))
- Recover goroutine panics and fix retries, leaks and sweeps in background loops ([60172a1](https://github.com/sislelabs/kuso/commit/60172a1af4e122d23ac3b6a6a629878b0391e16e))
- Run backup-script tests under bash before busybox ([8d07599](https://github.com/sislelabs/kuso/commit/8d07599f9371c2c4b783b3a84cbc49fb413b646f))

### 🐛 Bug Fixes
- Fix backup download status, secret overwrite and config exposure in data paths ([0c5cda2](https://github.com/sislelabs/kuso/commit/0c5cda2bd55bbee14af45b4241cbb0f4552cf66d))
- Fix CLI dry-run, confirmations and docs drift; gate releases on CI ([50c1583](https://github.com/sislelabs/kuso/commit/50c15835f630d8426b5eef0f002e4d0f2dae0fe3))
- Fix confirm dialog, stale canvas and lossy settings forms in the web UI ([0494f6f](https://github.com/sislelabs/kuso/commit/0494f6f10d0223c4dec0e415c3b6662445b1b5a7))
- Fix builds, log streams, addons and settings writes in server background paths ([6c66562](https://github.com/sislelabs/kuso/commit/6c6656278011540e757628fea4e79f672661e670))
- Fix service rename, revision revert and name limits in the control plane ([c0842c3](https://github.com/sislelabs/kuso/commit/c0842c361a13268d1c3bef67ea085e1faefd7801))
- Fix chart churn, shared-disk rollouts and cron env in operator charts ([37afb67](https://github.com/sislelabs/kuso/commit/37afb67b8e32e9b5da8b733586306c765d2b9cb2))

### 🧹 Chores
- Remove July review docs superseded by the consolidated open-findings list ([12fd19c](https://github.com/sislelabs/kuso/commit/12fd19c5e19e32a6f068e57277f33ce3dcbc7880))

## [0.27.7] — 2026-09-30

### Other
- Keep live build logs and say when a build log has expired ([25e23be](https://github.com/sislelabs/kuso/commit/25e23be163d446689091c8f3207b9ed887193e49))
- Let kuso-server read cert-manager Certificates ([bc4eb3e](https://github.com/sislelabs/kuso/commit/bc4eb3e3442967c316b1f52b0701720983b2961d))

## [0.27.6] — 2026-09-30

### Other
- Find node-local data from PVCs instead of listing PersistentVolumes ([e2ec6fa](https://github.com/sislelabs/kuso/commit/e2ec6facc867b92b1b2c63ace00323460d1f7f78))

## [0.27.5] — 2026-09-30

### Other
- Harden rollback, add restart and release retry, surface build state ([ead51ea](https://github.com/sislelabs/kuso/commit/ead51ea5126ba1eef5daa1e1f47e304128f9bc10))
- Purge stale data when creating a PR preview addon clone ([61d0fe0](https://github.com/sislelabs/kuso/commit/61d0fe01d99f11103dd40f0c5ab01901543dff8b))
- Confirm destructive maintenance actions and show backup, orphan and update state ([a177a32](https://github.com/sislelabs/kuso/commit/a177a32990cd684fc397eee6f9ead668b90fcde1))
- Guard addon data on re-add, node removal and orphan cleanup ([04e62c7](https://github.com/sislelabs/kuso/commit/04e62c7fb6fa53f2b877fa325fd47f6f988a83fd))
- Make non-production sleep a toggle in service settings ([402eff8](https://github.com/sislelabs/kuso/commit/402eff8c420c13a5fd153941365d5cac4e98ee7a))
- Open onboarding to editors and tidy GitHub and addon flows ([42e68ad](https://github.com/sislelabs/kuso/commit/42e68ad5e515d4e636d081c0b3e678212d4a9265))
- Wire build-history cleanup into service delete ([361b870](https://github.com/sislelabs/kuso/commit/361b870ad251d87b337e5aff479d862e23ac30d8))
- Mask cron failure webhooks and audit destructive deletes ([ea94262](https://github.com/sislelabs/kuso/commit/ea94262a2b614a04a7490b371bbb1f318387ff75))
- Reclaim preview volumes, external addon secrets and build history on delete ([918d1fb](https://github.com/sislelabs/kuso/commit/918d1fb16e095f158d69060c0d865f9a9f47ec44))
- Show live build, release failures and config history on Deployments ([325cf18](https://github.com/sislelabs/kuso/commit/325cf1876b0b6ac8456ff92b105ad8c12d8d9426))

### ✨ Features
- Add restart, wake and crash banner to the service overlay ([e7bddae](https://github.com/sislelabs/kuso/commit/e7bddae2240f94d17b061021bbf62300c5fb8591))

### 🐛 Bug Fixes
- Fix the overlay render loop and tidy live-build and backup rows ([6ab496b](https://github.com/sislelabs/kuso/commit/6ab496b693df8c3eabd21ec5fbb323fd8bb0c2e0))

## [0.27.4] — 2026-09-29

### Other
- Simplify the Variables tab into one list ([beb92a2](https://github.com/sislelabs/kuso/commit/beb92a2f7aa5d74a4fa9e85bf19ff5c39868dc48))

## [0.27.3] — 2026-09-29

### Other
- Give cron and run pods public egress, fix instance SQL browser ([ba2f6db](https://github.com/sislelabs/kuso/commit/ba2f6dba392fa3da2ba9359ff8c0ea5126fd157f))

## [0.27.2] — 2026-09-28

### Other
- Fill project and service into crash-card fix commands ([d1a6c09](https://github.com/sislelabs/kuso/commit/d1a6c09ca4e65bebb7cbfee3b2e74c63f67d2c89))

## [0.27.1] — 2026-09-28

### Other
- Watch pods in every namespace for crash alerts, skip Job pods ([17763e8](https://github.com/sislelabs/kuso/commit/17763e80ce0a61df21450ef4538a2b5a1f320f53))

## [0.27.0] — 2026-09-28

### Other
- Run addon admin commands on the CloudNativePG primary ([e7eb048](https://github.com/sislelabs/kuso/commit/e7eb048cad65089043f8e0a6de065e56dcc5cdb5))
- Map compose env by variable shape and diagnose missing capabilities ([c4c7e88](https://github.com/sislelabs/kuso/commit/c4c7e8827576a91049a69e896131f30faadb586b))
- Alert on 5xx rate, p95 latency, certificate expiry and DNS mismatch ([df26f84](https://github.com/sislelabs/kuso/commit/df26f840c5373b60159b54b5bc439a1515f003d7))
- Let kuso-server delete the namespaces it creates ([3ea5df6](https://github.com/sislelabs/kuso/commit/3ea5df673ed0adb2bb7c91b99eefbc3fe6769224))

### ✨ Features
- Add watch paths, private registries, CI gating, plan diffs, DX fixes ([daf8348](https://github.com/sislelabs/kuso/commit/daf8348f17829cae7c9f3539126027457ae43a26))
- Add log drains and a metrics export endpoint ([460c768](https://github.com/sislelabs/kuso/commit/460c7683ba587b7639e5d90ea44a3fee2191ccfb))

## [0.26.18] — 2026-09-28

### Other
- Reap snapshot Jobs and report shared-key resyncs ([4bd2408](https://github.com/sislelabs/kuso/commit/4bd2408eda45f4e2265f47543e273ecd97ae97ae))

## [0.26.17] — 2026-09-28

### Other
- Match wildcard hosts on wake, heal old clones, size marketplace apps ([b7a93ad](https://github.com/sislelabs/kuso/commit/b7a93adcc762460a8f68ed385a9bac6c5851fd71))
- Pick the pg_dump client by server version in backups and snapshots ([3b5ee84](https://github.com/sislelabs/kuso/commit/3b5ee8418ed7f62f1a74acf85f228a9da4210446))
- Retry a failed release Job instead of reusing its failure ([a2a6070](https://github.com/sislelabs/kuso/commit/a2a6070977780ed204d1a2a8e3703b510223cd5f))
- Report an unset subscription as everything it mounts ([cc4a698](https://github.com/sislelabs/kuso/commit/cc4a698f962566c9451f22252a1bf6d37fc7ec41))

## [0.26.16] — 2026-09-28

### Other
- Finish project delete cleanup when a leftover can't be removed ([e0728a8](https://github.com/sislelabs/kuso/commit/e0728a8a90c1c6dbf5378da2bcfb59a1fe083f19))

## [0.26.15] — 2026-09-28

### Other
- Fall back to v1 Endpoints when EndpointSlices are forbidden ([25b8b92](https://github.com/sislelabs/kuso/commit/25b8b92363c90a4a56721287bce33bbf223ea906))

## [0.26.14] — 2026-09-28

### Other
- Route user /healthz to the app and read readiness from EndpointSlices ([b49b1ad](https://github.com/sislelabs/kuso/commit/b49b1ad760076daf3c156b286c72d7142d5ad550))

## [0.26.13] — 2026-09-28

### Other
- Give new services a default pod size ([70c8c47](https://github.com/sislelabs/kuso/commit/70c8c47a804c58bbc7cd5156b8352e600ec99b50))
- Sleep non-production envs by default and allow sleep with autoscaling ([148a7d6](https://github.com/sislelabs/kuso/commit/148a7d602c0bcb29e19a95d07cee0cb44c41af51))
- Drop a native env clone's conn Secret and data PVCs on delete ([52c15c6](https://github.com/sislelabs/kuso/commit/52c15c6fabb7eab7c410a6dcef9001ebdc626a79))

### 🐛 Bug Fixes
- Fix the remaining e2e findings and record revisions for all edits ([1e64b71](https://github.com/sislelabs/kuso/commit/1e64b71c6aed2525c821c99d6fd0f5e5fe2ec748))

## [0.26.12] — 2026-09-28

### Other
- Stop Discord cards repeating themselves; fix env-group release race ([3b6b46c](https://github.com/sislelabs/kuso/commit/3b6b46cb00545929f6f4c3d47a65c4ed9c0a2a67))

## [0.26.11] — 2026-09-28

### Other
- Report shared-secret subscribers and correct the skill's defaults ([24181cb](https://github.com/sislelabs/kuso/commit/24181cbf466b6d35d9f1c1fb74d0e243f1f719db))
- Explain release-hook failures and drop clone tokens on every exit ([669b5b7](https://github.com/sislelabs/kuso/commit/669b5b7fd0a11c028c98f34739136aed180a054e))
- Isolate PR previews from production addons and shared secrets ([95ec799](https://github.com/sislelabs/kuso/commit/95ec799190850cae6c2512c140cea37629a3e28a))
- Delete env-group clone services through DeleteService ([0d8b924](https://github.com/sislelabs/kuso/commit/0d8b924752321540f83c2599b504cfa32d076b1c))
- Seed env DB clones with a version-matched pg_dump ([f4c1f59](https://github.com/sislelabs/kuso/commit/f4c1f59d318bd6aeb110391823ea438d9faf4ee1))

## [0.26.10] — 2026-09-28

### Other
- Wait for addons before kuso run and cron commands start ([65dbec9](https://github.com/sislelabs/kuso/commit/65dbec9414efc3b34cd7ea6cb76dc7082be6476d))
- Put a plain one-line summary in the Discord message content ([1cfe7cd](https://github.com/sislelabs/kuso/commit/1cfe7cd33a10a65a7f1f2cfa4de02bee6c82316f))

### 🐛 Bug Fixes
- Fix server-side addon access for custom-namespace projects ([2bb29f9](https://github.com/sislelabs/kuso/commit/2bb29f9d6a68f475de217693a87af76a48a37960))
- Fix env isolation, seed networking and multi-repo service add ([780a899](https://github.com/sislelabs/kuso/commit/780a89905f1722a785137c49c9971dcff93dc063))

## [0.26.9] — 2026-09-28

### Other
- Reclaim PVCs, conn and TLS secrets on env-group delete ([c99af34](https://github.com/sislelabs/kuso/commit/c99af349e78903b00cb5917faf2a46c3c4f2746e))

## [0.26.8] — 2026-09-28

### Other
- Redesign notification cards and fix delivery bugs ([0215d2a](https://github.com/sislelabs/kuso/commit/0215d2a6f89d3e80801814d45bbeb4945496a95f))

### 🐛 Bug Fixes
- Fix(builds): backfill the hold stamp on upgrade, correct the third OOM surface ([08ebf8b](https://github.com/sislelabs/kuso/commit/08ebf8b4877c741b3676a6e978da055242469a25))
- Fix(builds): bound the promotion hold, cap BuildKit parallelism, correct the OOM advice ([2908f3a](https://github.com/sislelabs/kuso/commit/2908f3aa7dfdd875a0f5df3e95acf4b40fc33077))

### 👷 CI
- Ci: remove the tag-triggered release workflow ([3b6db19](https://github.com/sislelabs/kuso/commit/3b6db19b72cc8d6a82516b96557296a277d47288))

## [0.26.7] — 2026-09-23

### Other
- Validate addon version and cron image to block helm manifest injection ([c89e7a2](https://github.com/sislelabs/kuso/commit/c89e7a26e2e04631905dd17a3cc3de583266ce1f))

### ⚡ Performance
- Perf(health): keep helm release Secrets out of the Secret informer ([347a0fe](https://github.com/sislelabs/kuso/commit/347a0fe01a9f294d4b62df3c3a51e28c6ab00ac3))
- Perf(health): stop listing every Secret payload on each reconcile scan ([2c4bcf4](https://github.com/sislelabs/kuso/commit/2c4bcf41b32d96d5a5c01c1f85e1255d8bb1deb2))

### 🐛 Bug Fixes
- Fix(web): show an error state when a query fails ([c418a95](https://github.com/sislelabs/kuso/commit/c418a9584e22b4c5da49034de150a69be524c0c6))
- Fix(cli): add get crons and show false for unsuspended crons ([81de0d7](https://github.com/sislelabs/kuso/commit/81de0d7d78e3db2964d09a302d47693e0b93f7c0))
- Fix(cli): parse day and week units in logs search --since/--until ([cfeae97](https://github.com/sislelabs/kuso/commit/cfeae97e64095912f51848b5e2fda7712c3c2e3a))
- Fix(cli): honour -o on notifications list and get ([3a56a54](https://github.com/sislelabs/kuso/commit/3a56a542040268ec9c32b216b9df6c732758f9d4))
- Fix(cli): add run list so it no longer creates a run ([d81fb40](https://github.com/sislelabs/kuso/commit/d81fb406ea50e133d0523a1b0e8629d643a3bcde))
- Fix(cli): reject unknown subcommands and stray positional args ([d365829](https://github.com/sislelabs/kuso/commit/d36582942ff2c60644ebc00ed868b439cd50b324))
- Fix(api): honour repo.defaultBranch on service create ([9a395d6](https://github.com/sislelabs/kuso/commit/9a395d6c0c5a0ffb4a0256c7a7745b3098afdb97))
- Fix(web): say the Variables tab edits service-wide values ([e086daa](https://github.com/sislelabs/kuso/commit/e086daa187fd2d0cba8fddd72554b96e4cf2febc))
- Fix(api): keep unsent pooler fields on addon update ([bc93705](https://github.com/sislelabs/kuso/commit/bc937051af92ecd6621bf944501a1173058221d8))
- Fix(web): wrap cluster config saves in the settings envelope ([965655c](https://github.com/sislelabs/kuso/commit/965655c7fa48222f82fd6c71dd4e01ffeeac851c))
- Fix(web): send admin password reset to the password route ([84397c8](https://github.com/sislelabs/kuso/commit/84397c85fc42b975fca1d1edd50907190bef9c1f))
- Fix(operator): normalise volume accessMode and reject unknown values ([d17bef8](https://github.com/sislelabs/kuso/commit/d17bef8f1db2ef5bc41ed1bbdd95434e77fca011))
- Fix(operator): gate env PDB and topology spread on the replica floor ([790a0f4](https://github.com/sislelabs/kuso/commit/790a0f404a99f8740f5dca2aaa3cc145c3b03d3f))
- Fix(operator): route custom-namespace sleep/stop ingress to a reachable activator ([d352a03](https://github.com/sislelabs/kuso/commit/d352a031d61ee5834a2674947d0993407372538b))
- Fix(operator): declare the repo fields the server writes in the CRD schemas ([f1f0a43](https://github.com/sislelabs/kuso/commit/f1f0a43b1b15e667aecafd13e944f24f7fc482a9))
- Fix(imagerelease): run release hooks off the heartbeat tick ([3942c0b](https://github.com/sislelabs/kuso/commit/3942c0bf026f7731d8dd0e7a86261fe4e9ee1b1f))
- Fix(backups): alert when backup health can't read a check for 3 ticks ([e9ef9dc](https://github.com/sislelabs/kuso/commit/e9ef9dc71b0c188ce7e74c45c23249ee19dbf36c))
- Fix(backups): sync custom-namespace S3 secret copies on settings save ([058523b](https://github.com/sislelabs/kuso/commit/058523b7607a4a85e650420be113f5d4c1d41fe3))
- Fix(backups): keep backup health state when an apiserver read fails ([f73b0e7](https://github.com/sislelabs/kuso/commit/f73b0e7e90d09282781bc2dbb66a4e079cd22132))
- Fix(backups): list the newest backups instead of the oldest 1000 keys ([a0f7132](https://github.com/sislelabs/kuso/commit/a0f7132409d4ffc5ae8c306451ec3a9fbd9a019d))
- Fix(activator): stamp last-activity before scaling a woken service up ([cbe351e](https://github.com/sislelabs/kuso/commit/cbe351e8cb3026257af5bcd1c0b11e12715c3751))
- Fix(runs): garbage-collect finished KusoRuns and skip them in the poller ([bc00071](https://github.com/sislelabs/kuso/commit/bc000716b6bbab13b0a2e61586c32ea844d85293))
- Fix(builds): stop the orphan sweep reaping live helm releases ([96baaf0](https://github.com/sislelabs/kuso/commit/96baaf0385a0b94fa27d42377c08790a221b39b9))
- Fix(errors): match error class names such as TypeError ([d239c8a](https://github.com/sislelabs/kuso/commit/d239c8a61f0c83395574f2bca3b6ee0cefafff18))
- Fix(errors): let errorscan catch up instead of trailing the prune edge ([1ad4b0b](https://github.com/sislelabs/kuso/commit/1ad4b0bacadf70e11e9d1cf89af38e9b2e0b9a85))
- Fix(errors): look up error groups by the FQ service name ([a0aa971](https://github.com/sislelabs/kuso/commit/a0aa9716ece5b563105f30aea884af4ef96e5ee0))
- Fix(logship): ship each container's log once instead of re-tailing it ([39e1683](https://github.com/sislelabs/kuso/commit/39e1683f76ab178f5bf62b1aba84cc31d9ccd21f))
- Fix(backups): make retention prune delete expired backups ([cd96d90](https://github.com/sislelabs/kuso/commit/cd96d9021adcff3f5dd73f99431c7cf9b24f03d0))
- Fix(cli): show the addon source for addon-supplied env vars ([3d52fce](https://github.com/sislelabs/kuso/commit/3d52fce697dd1f3e41b986a7b81affa5b01c6fc3))
- Fix(web): keep addon and managed vars out of bulk env edits ([ffdf5dd](https://github.com/sislelabs/kuso/commit/ffdf5ddf76e8133f407c443135637bb9d4df7a1f))
- Fix(github): refuse a preview whose database clone fails ([fa9865a](https://github.com/sislelabs/kuso/commit/fa9865a5879c875e83408b81ca5eaeb7c9610e17))
- Fix(addons): refuse isolated envs whose explicit refs would stay on production ([d04b660](https://github.com/sislelabs/kuso/commit/d04b6609074990e333107ea20d96560c48a8e64e))
- Fix(addons): stop mounting sibling addons that share a subscribed prefix ([ce07b7a](https://github.com/sislelabs/kuso/commit/ce07b7a6b97cb8ebaeb1217b2ea7d9c67ad1d456))
- Fix(spec): keep service crons out of apply prune and export ([7c307d8](https://github.com/sislelabs/kuso/commit/7c307d83f1baed42eeccd1cdb14a90b47555c385))
- Fix(spec): keep env-scoped clones out of apply prune and export ([0e14a9a](https://github.com/sislelabs/kuso/commit/0e14a9ae1acb06b1e87ceea9fc3bf1eca333a946))
- Fix(projects): keep env-scoped addons while a sibling env still uses them ([c33be96](https://github.com/sislelabs/kuso/commit/c33be96b35c17c8dcafab4a0b2df71f16fcad36a))
- Fix(addons): keep a reattached instance database when re-add fails ([9f07db3](https://github.com/sislelabs/kuso/commit/9f07db323ed2e90013e23f07ba33c6406e7197c5))
- Fix(addons): refuse instance databases owned by another project ([ba1adc4](https://github.com/sislelabs/kuso/commit/ba1adc42dd55881b0a1fdf77908413fdbb1d9ff5))
- Fix(api): redact repo URL credentials for every caller ([6f3a0c3](https://github.com/sislelabs/kuso/commit/6f3a0c321e42976658ca37351b4f1ff107f123dc))
- Fix(builds): scrub clone credentials from the build workspace ([0b667d2](https://github.com/sislelabs/kuso/commit/0b667d28785822c46fb09bb3ae194d7a122ca4df))
- Fix(builds): mint GitHub clone tokens only for github.com repos ([7db4648](https://github.com/sislelabs/kuso/commit/7db4648d8f5552e92fca64d00cc601509abbe2ee))
- Fix(auth): stop user:write holders from granting beyond their own perms ([49cb960](https://github.com/sislelabs/kuso/commit/49cb960f54d6c896f3c3b7c44ef875ea89ac7c84))
- Fix(addons): verify ownership before listing addon pods ([8d8e2d1](https://github.com/sislelabs/kuso/commit/8d8e2d1a3787d2838b0d2241c7720dfc263064aa))
- Fix(crons): refuse service crons on the project cron update route ([33934f2](https://github.com/sislelabs/kuso/commit/33934f2f78f63e2a642dda33ac63b1c06db8d03d))
- Fix(builds): scope rollback and cancel to the caller's project ([cc2b00c](https://github.com/sislelabs/kuso/commit/cc2b00ca5f66d2ddec64e3c157ec8d0589d64f5d))
- Fix(projects): refuse system and foreign namespaces on project create ([132c979](https://github.com/sislelabs/kuso/commit/132c9792b7c66acb05f2871de774edff19442b65))
- Fix(api): strip release manifest and managedFields from CR responses ([72993ad](https://github.com/sislelabs/kuso/commit/72993ad502861186799a21fae5971059d6161e7b))
- Fix(addons): only adopt external Secrets labelled for the addon ([3680fa9](https://github.com/sislelabs/kuso/commit/3680fa96718147c3b0cc34201c06044679e5166b))
- Fix(backups): retry the control-plane backup too ([0d5719f](https://github.com/sislelabs/kuso/commit/0d5719f198f05086765f166a3b4091c50ab80dc2))

### 👷 CI
- Ci: pin pnpm version for the web job ([7009162](https://github.com/sislelabs/kuso/commit/70091627128b9eac51bebfc94e29ac539fdbb9e7))

### 🧪 Tests
- Test(addons): check Delete drops an instance clone's database ([8577055](https://github.com/sislelabs/kuso/commit/85770552c328ad494e915d9096ef4002bf8013ae))
- Test(projects): seed a sibling env in the resumed env-delete test ([316d0a6](https://github.com/sislelabs/kuso/commit/316d0a6fd4e245560b6c4c38b72a2f0d5ba8770d))
- Test(addons): fail when refresh leaves a project addon after the clone ([b67ad5d](https://github.com/sislelabs/kuso/commit/b67ad5da27f5f6bbb2cf0fab9cfda9efb8c49f7a))
- Test(previewdb): pin the source-to-clone conn pairing map ([9ffd72e](https://github.com/sislelabs/kuso/commit/9ffd72e871ee462462a6d81b214f8ec2073c6922))
- Test(db,metrics): make stateful tests re-runnable ([e4473ae](https://github.com/sislelabs/kuso/commit/e4473ae04a693181f8b301839cfce8004785beca))
- Test(alerts): truncate backdated stamp to Postgres precision ([a51bbbd](https://github.com/sislelabs/kuso/commit/a51bbbdfb07c3b9dd4c9539aa6c14c2b7a337f34))

## [0.26.6] — 2026-09-23

### 🐛 Bug Fixes
- Fix(backups): stop re-alerting on every restart, retry failed runs ([d5c1a70](https://github.com/sislelabs/kuso/commit/d5c1a7054675a4b259070f634a02999aca48f562))

## [0.26.5] — 2026-09-23

### 🐛 Bug Fixes
- Fix(backups): stream s3 addon backups with rclone instead of staging on disk ([dfd0bc7](https://github.com/sislelabs/kuso/commit/dfd0bc7c626bc31d173eeed4352c0930b440c65c))

## [0.26.4] — 2026-09-23

### 🐛 Bug Fixes
- Fix(addons): label the s3 init hook pod so NetworkPolicy admits it ([cd2921a](https://github.com/sislelabs/kuso/commit/cd2921ada41ee29f114e9c456c388bc6a441f906))

## [0.26.3] — 2026-09-23

### 🐛 Bug Fixes
- Fix(health): never flag the control-plane DB credential as an orphan ([7264b07](https://github.com/sislelabs/kuso/commit/7264b07239262ec71250e6af0ae40f5bf93e5cd1))

## [0.26.2] — 2026-09-23

### 🐛 Bug Fixes
- Fix(addons): stop deletion leaking databases and conn secrets ([6f272b1](https://github.com/sislelabs/kuso/commit/6f272b1dcdf8a85653e7f1b247953f42d9ba10c9))

## [0.26.1] — 2026-09-22

### 🐛 Bug Fixes
- Fix(netpol): target the project's workload namespace, not the release ns ([99b586d](https://github.com/sislelabs/kuso/commit/99b586d734f332807ce52057565c578e0021604f))

## [0.26.0] — 2026-09-22

### 🐛 Bug Fixes
- Fix(ui): report real disk usage and real DB stats instead of constants ([fb02d71](https://github.com/sislelabs/kuso/commit/fb02d714e6217d1209a137ef0f76efc6e16c79d5))
- Fix(netpol): restore project reconcile broken by a chomped newline ([60362c2](https://github.com/sislelabs/kuso/commit/60362c2c83f70017142369ceb4bfdf8a6557392f))
- Fix(backups): match the pg client major to the server so dumps restore ([679e97b](https://github.com/sislelabs/kuso/commit/679e97b03591e6d18a1f68efad016db0af3fae7a))
- Fix(backups): back up every logical DB, propagate the S3 secret, stop false failures ([d4e0750](https://github.com/sislelabs/kuso/commit/d4e0750dae3aa94376ef437491045c86566764cd))
- Fix(builds): stop builds starving the control plane ([b69c64c](https://github.com/sislelabs/kuso/commit/b69c64c622594a0156c1b242a41f71050b8f3a4b))

## [0.25.30] — 2026-09-03

### 🐛 Bug Fixes
- Fix(envs): refuse an env GROUP name in DeleteEnvironment instead of reporting success ([d816f5f](https://github.com/sislelabs/kuso/commit/d816f5fe2b418e192271b5c8ad3c9595ebf99326))

## [0.25.29] — 2026-09-03

### 🐛 Bug Fixes
- Fix(previews): key the addon clone swap off the true source, not the clone name ([42fa385](https://github.com/sislelabs/kuso/commit/42fa3852ea3112b0dfdeed2ca0e81d8020f85728))

## [0.25.28] — 2026-09-02

### ✨ Features
- Feat(cli): kuso version also prints the server's version ([b42fe7d](https://github.com/sislelabs/kuso/commit/b42fe7d46bcf6efcca470e7eaab596a1c2dd00f5))

### 🐛 Bug Fixes
- Fix(addon): pooler accepts 1000 client connections, not 200 ([caae9eb](https://github.com/sislelabs/kuso/commit/caae9eb59daae1d82c856d2ef302ed155b60e53a))

## [0.25.27] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addons): env refresh keeps the env's envFrom order ([ba0b314](https://github.com/sislelabs/kuso/commit/ba0b31470c63f5e948050854693a4585586ed7fb))

## [0.25.26] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): external-backend pooler pods get public egress ([e50bf82](https://github.com/sislelabs/kuso/commit/e50bf8232cfa12986d6fe07cf38a62f2a0c233cb))

## [0.25.25] — 2026-09-02

### 🐛 Bug Fixes
- Fix(backup): make postgres restore survive a newer pg_dump than the server ([918de15](https://github.com/sislelabs/kuso/commit/918de1576bbc3339d168b4196038cbdf9064a7d3))

## [0.25.24] — 2026-09-02

### 🐛 Bug Fixes
- Fix(backuphealth): read control-plane success from the CronJob, not GC'd Jobs ([2e2ba71](https://github.com/sislelabs/kuso/commit/2e2ba7150cd7f94487ea515b1184c18978e3236b))

## [0.25.23] — 2026-09-02

### 🐛 Bug Fixes
- Fix(backup): move control-plane backup to 23:00 UTC ([e2f1e51](https://github.com/sislelabs/kuso/commit/e2f1e511c406441fe19406a4e0faccf1954ed7f2))
- Fix(backuphealth): size the control-plane stale window for a daily cadence ([a13054e](https://github.com/sislelabs/kuso/commit/a13054e336f0d88ee44a065148c282786d872e7f))
- Fix(backup): control-plane backup daily, re-key retention slots ([b24bfa1](https://github.com/sislelabs/kuso/commit/b24bfa1d7c8203099cc362b2dfb348965c394483))

## [0.25.22] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): pooler config changes roll the PgBouncer pod ([455cef9](https://github.com/sislelabs/kuso/commit/455cef96bf770941894c5c63a4974974c95233fa))

## [0.25.21] — 2026-09-02

### ✨ Features
- Feat(addon): pooler.poolSize caps PgBouncer's backend pool ([6137990](https://github.com/sislelabs/kuso/commit/61379904be4842e329c089cf0c0276dbc17a7b77))

### 🐛 Bug Fixes
- Fix(cli): shared-secret unset reports the services it unsubscribed ([e772000](https://github.com/sislelabs/kuso/commit/e77200018d856d973dbbd0f6a66e011aeb75a5b1))

## [0.25.20] — 2026-09-02

### 🐛 Bug Fixes
- Fix(env): propagation restores an environment's own addon clones ([f99d723](https://github.com/sislelabs/kuso/commit/f99d723356353417be6d184dd6fef40adc8315a8))

## [0.25.19] — 2026-09-02

### 🐛 Bug Fixes
- Fix(backup): pull the :latest backup image on every run ([b085cea](https://github.com/sislelabs/kuso/commit/b085cea06a6913730eca5a6c3932d87a4be44688))

## [0.25.18] — 2026-09-02

### 🐛 Bug Fixes
- Fix(env): an environment's own addon clones always mount last ([c2dbb1e](https://github.com/sislelabs/kuso/commit/c2dbb1ec874ed54b9f44a9bd41a13b6b05ec9bb1))

### 🧪 Tests
- Test(env): pin clone-last ordering at the propagation layer ([985d878](https://github.com/sislelabs/kuso/commit/985d8789cf2c6cf42ae0a7308fad8e8613958d5a))

## [0.25.17] — 2026-09-02

### 🐛 Bug Fixes
- Fix(health): wire the registry probe into the scanner that serves the report ([593a2c4](https://github.com/sislelabs/kuso/commit/593a2c479784aadad268841a3889d69ffb33824a))

## [0.25.16] — 2026-09-02

### ✨ Features
- Feat(health): flag environments whose image is gone from the registry ([3e01062](https://github.com/sislelabs/kuso/commit/3e01062c94aff7c347c75912de17e9411c736d6c))

### 🧪 Tests
- Test(builds): pin that the image sweep protects staging env images ([3bc56d1](https://github.com/sislelabs/kuso/commit/3bc56d1bbbce1860777f3931c382acf093e2fd9f))

## [0.25.15] — 2026-09-02

### 🐛 Bug Fixes
- Fix(env): wait-for-addons is soft for app pods, strict for the release Job ([9c5077b](https://github.com/sislelabs/kuso/commit/9c5077bbcf64864c5a034e739244d97560d6fc58))

## [0.25.14] — 2026-09-02

### ✨ Features
- Feat(cli): addon pods, and --set on resync-external ([e6a7f9f](https://github.com/sislelabs/kuso/commit/e6a7f9f38c16e27e7e9728bf8d14d4d81dc3a858))
- Feat(env): make per-environment overrides visible ([2e84ed4](https://github.com/sislelabs/kuso/commit/2e84ed4f46c6608a1206d8ad5b09328538a27f87))

### 🐛 Bug Fixes
- Fix(env): wait for addons before starting the app container ([22ddade](https://github.com/sislelabs/kuso/commit/22ddade22f25a278e9fba62e0b504b6bcc555e92))
- Fix(shared-secret): unset no longer crashes subscribed services ([817bc82](https://github.com/sislelabs/kuso/commit/817bc8281cdb363dc43c4ffa6801072abeb7cf53))
- Fix(addon): clean up and rotate external credentials ([b0a6879](https://github.com/sislelabs/kuso/commit/b0a687913d6ec2c5de17cc41a92d0b200e019665))
- Fix(backup): ship pg_dump 18 so external Postgres backups run ([2f42b22](https://github.com/sislelabs/kuso/commit/2f42b227d03b2705bc445052cf2d975a23651878))

## [0.25.13] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): subscribing an addon now mounts its conn secret ([0f701cd](https://github.com/sislelabs/kuso/commit/0f701cd55aaeed480e00f30b510b88ab864d30f3))

## [0.25.12] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): publish DIRECT_URL for external addons ([720b861](https://github.com/sislelabs/kuso/commit/720b86161013dba1143dff8613c8ad6143ac3907))

## [0.25.11] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): publish POOLER_* keys for external addons ([72eb41e](https://github.com/sislelabs/kuso/commit/72eb41e5708a296a59b11172e13659441dc09b72))

## [0.25.10] — 2026-09-02

### 🐛 Bug Fixes
- Fix(env): resolve refs to env-scoped clones, and 400 unknown refs ([a56bec5](https://github.com/sislelabs/kuso/commit/a56bec5adad6313d69e4a763b0e466da4748f209))

## [0.25.9] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): re-assert a preview env's own clone conn ([4189e7f](https://github.com/sislelabs/kuso/commit/4189e7f3341eed4824d91b6c2ea40f7e2bf33d26))

## [0.25.8] — 2026-09-02

### ✨ Features
- Feat(addon): expose the pods backing an addon ([e73f347](https://github.com/sislelabs/kuso/commit/e73f347d556fcf460ce621a9b11f3365930c1f1b))

## [0.25.7] — 2026-09-02

### ✨ Features
- Feat(addon): make external addons behave like external addons ([2d3df3c](https://github.com/sislelabs/kuso/commit/2d3df3cda800b01c2661312b3dfb352dcc359a8d))

## [0.25.6] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): plumb pooler externalBackend/host/port end to end ([ccc0aa7](https://github.com/sislelabs/kuso/commit/ccc0aa7f80656b456e5476794eac695bbaf0cd0e))

## [0.25.5] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): carry externalCredentials through the wire mapping ([d541a02](https://github.com/sislelabs/kuso/commit/d541a0213ad1a3d84f3025f6aa85bda8719f7d6b))

## [0.25.4] — 2026-09-02

### ✨ Features
- Feat(addon): create the external Secret instead of requiring one ([0d1802b](https://github.com/sislelabs/kuso/commit/0d1802bf86f0f8df9827e5b94ef0f8ade83c6a24))

## [0.25.3] — 2026-09-02

### ✨ Features
- Feat(addon): let the postgres pooler front an external database ([612b533](https://github.com/sislelabs/kuso/commit/612b5331de2b1d999787d1c43ae68da9c911288c))

## [0.25.2] — 2026-09-01

### 🐛 Bug Fixes
- Fix(backup): stop the API dropping spec.backup.bucket ([331355a](https://github.com/sislelabs/kuso/commit/331355aa5e9343da6ab42e79a90e26167d1da7e7))

## [0.25.1] — 2026-09-01

### 🐛 Bug Fixes
- Fix(backup): make addon backups actually reach the DB and S3, add per-addon bucket ([92ebe66](https://github.com/sislelabs/kuso/commit/92ebe664594f03c2ca6eeba065028cb0868b277f))

## [0.25.0] — 2026-08-27

### Other
- Merge: platform review fixes (3 criticals + 6 highs) ([b81813b](https://github.com/sislelabs/kuso/commit/b81813b40362367b745360d2fc44adf12b1aa9f8))

### ✨ Features
- Feat: prune archived build records in the daily janitor ([fb8962f](https://github.com/sislelabs/kuso/commit/fb8962f95eeaae3a9d5a1884875ef7f278eb825f))

### 🐛 Bug Fixes
- Fix: propagate image on redeploy, clamp label values, gate cron promotion ([3f1b576](https://github.com/sislelabs/kuso/commit/3f1b576c1555b5b53ca9d7ecc274211fac89fea0))
- Fix: stop KusoRun leaking production env values and credentials to viewers ([36f8456](https://github.com/sislelabs/kuso/commit/36f8456fd95776fef53000c8bde347a898f315f5))
- Fix: stop the preview env literal dropping ten service-derived fields ([1976e54](https://github.com/sislelabs/kuso/commit/1976e543f7f87cfa8b90a7099fb1558bdb3c2115))
- Fix: contain panics in the remaining background loops ([e7096ce](https://github.com/sislelabs/kuso/commit/e7096ceb37b8c6f125a1da4f324f233e34232dcc))
- Fix: count direct instance admins in the bootstrap promotion gate ([42bf6b3](https://github.com/sislelabs/kuso/commit/42bf6b39d25eabc1530f848d810171d140113224))
- Fix: stop the image sweep untagging live images in other namespaces ([8ffc1ae](https://github.com/sislelabs/kuso/commit/8ffc1ae8ffd3f3de078af26bed36536d16ed6c8c))
- Fix: never mark a build succeeded when the release gate did not run ([2968213](https://github.com/sislelabs/kuso/commit/2968213cf4797909b38f05bd53ae5c07c0338045))
- Fix: stop addon refresh repointing scoped envs at the production database ([cc43e48](https://github.com/sislelabs/kuso/commit/cc43e484f6d4232f84db1311a9c4fb3b19afdec6))

## [0.24.1] — 2026-08-24

### 🐛 Bug Fixes
- Fix: clear env-CR literals that shadow a managed secret value ([6c0da15](https://github.com/sislelabs/kuso/commit/6c0da156e106e4ad5886575a1decf217fc4d3652))

## [0.24.0] — 2026-08-24

### ✨ Features
- Feat: show addon-supplied env vars in the Variables tab ([b5c9e2f](https://github.com/sislelabs/kuso/commit/b5c9e2f8737dab5eed4ac92d5c79ad299063483f))

## [0.23.5] — 2026-08-24

### 🐛 Bug Fixes
- Fix: load env values up front so every var row is editable ([1feb40d](https://github.com/sislelabs/kuso/commit/1feb40db1eb540ba1fdd7b83ecc365531a9c1848))

## [0.23.4] — 2026-08-24

### 🐛 Bug Fixes
- Fix: let secret-backed env vars be rotated and renamed ([7df8a14](https://github.com/sislelabs/kuso/commit/7df8a14782ddefe4191afacb64e649832ab95d39))

## [0.23.3] — 2026-08-24

### 🐛 Bug Fixes
- Fix: stop baking credential-looking literals into published images ([9e407cd](https://github.com/sislelabs/kuso/commit/9e407cdf956c4ffae0104c80bb8d06cc717283dd))

## [0.23.2] — 2026-08-22

### 🐛 Bug Fixes
- Fix: add a root .dockerignore so make ship stops failing on node_modules ([3ac1f58](https://github.com/sislelabs/kuso/commit/3ac1f5836a9e1cb9041b7aa535b93a39ed82a320))
- Fix: let the logs panel scroll back to the start of the archive ([da22d86](https://github.com/sislelabs/kuso/commit/da22d866cc3f5237d2b89119b9d520b2a2af97ff))
- Fix: make the 7d/30d range pickers actually query 7d/30d ([bc19dd7](https://github.com/sislelabs/kuso/commit/bc19dd7d172f45f5954c0977f4766ed6af7342a9))
- Fix: close cross-project log reads, CSRF bypass, and add a CI test gate ([ab04d20](https://github.com/sislelabs/kuso/commit/ab04d2069c17f8a5a40007fe2317ac8aaa98b581))

## [0.23.1] — 2026-08-19

### ✨ Features
- Feat(builds): wire Spec.BuildArgs into dockerfile + nixpacks as the non-secret build-time channel ([08b6ceb](https://github.com/sislelabs/kuso/commit/08b6ceb28636d5901482732ee90e6631f15f2a3d))

### 📝 Docs
- Docs(skill): teach the build-time secret model, buildArgs, service state, and the JSON error envelope ([1b823f6](https://github.com/sislelabs/kuso/commit/1b823f6c1936f9f0a49e677aa821429795130007))

## [0.23.0] — 2026-08-19

### Other
- Ops(deploy): scope server RBAC to managed namespaces, harden control-plane backup ([4549e2d](https://github.com/sislelabs/kuso/commit/4549e2da5d2f1037f5d2422a5bdacc94792f0541))

### ✨ Features
- Feat(mcp): credentials-file fallback, larger error bodies, envelope-aware errors; docs: skill accuracy ([7f6c141](https://github.com/sislelabs/kuso/commit/7f6c141ee833eb283c9f83bdbfc2425bf4710218))
- Feat(cli): friendly unconfigured-state error, uniform error handling, full service alias, discovery-based destructive guards ([8844540](https://github.com/sislelabs/kuso/commit/884454055ce6af89ce2e203afded1f4c76e912f8))
- Feat(web): inline form validation, shared loading/empty states, light-mode palette, service-state badges ([d456f2f](https://github.com/sislelabs/kuso/commit/d456f2ffb28b004258ca11aca9e18ba20a011676))
- Feat(perf,ux): batched dashboard endpoint, informer-cached reads, JSON error envelope, service-state rollup ([2606757](https://github.com/sislelabs/kuso/commit/26067570bbe6b05a4f807631c78fd5daf70628fe))

### 🐛 Bug Fixes
- Fix(resilience): per-loop liveness heartbeat, backup integrity, safe terminal states ([b952661](https://github.com/sislelabs/kuso/commit/b952661605e118ac27024784272da52f8fb946b4))
- Fix(security): close cross-tenant IDOR, secret leaks, SSRF, and auth gaps ([60878a1](https://github.com/sislelabs/kuso/commit/60878a15278e16a44365f9873d9b5accf4f10b07))

### 🧪 Tests
- Test(server): cover KUSO_LOG_LEVEL parsing ([b211d0e](https://github.com/sislelabs/kuso/commit/b211d0e8e050f3d6eca57e7983ddd3e4e4c04c09))

## [0.22.21] — 2026-08-17

### 🐛 Bug Fixes
- Fix(security)/fix(cli)/fix(mcp)/fix(web)/feat(resilience): platform-review remediation batch ([8b22923](https://github.com/sislelabs/kuso/commit/8b22923c3611a29ac0592cc9f0dea703d8358c55))

## [0.22.20] — 2026-08-17

### 🐛 Bug Fixes
- Fix(security)/feat(ops): editor secret-leak fixes + audit trails + ops hardening ([622a591](https://github.com/sislelabs/kuso/commit/622a591359ac99659e2ceb5c2203e63900b213d6))

## [0.22.19] — 2026-08-17

### ✨ Features
- Feat(builds): atomic same-repo promotion + security hardening batch ([b215fc9](https://github.com/sislelabs/kuso/commit/b215fc9ade6646d60d7e48471324ea2a8fbb0b24))

## [0.22.18] — 2026-08-12

### 🐛 Bug Fixes
- Fix(env-groups): clones no longer inherit custom domains or an ambiguous displayName ([afb95a1](https://github.com/sislelabs/kuso/commit/afb95a1d60568b5b593f878dfb10a60c0753fc34))

## [0.22.17] — 2026-08-12

### 🐛 Bug Fixes
- Fix: platform-wide security + data-safety fixes from full adversarial review ([9321ca0](https://github.com/sislelabs/kuso/commit/9321ca02eccf99a92299c8165dc2facef4c89481))

## [0.22.16] — 2026-08-11

### 🐛 Bug Fixes
- Fix(security): repo-URL deploy-token credentials no longer leak to non-admins ([322df02](https://github.com/sislelabs/kuso/commit/322df02f0b6365ea4c06600bdaccb0d445e74521))

## [0.22.15] — 2026-08-09

### ✨ Features
- Feat(auth): per-request permission resolution + instance editors can create projects ([1ac570c](https://github.com/sislelabs/kuso/commit/1ac570cb89e5957b7f4a7e42069bbdb40d304333))

### 🐛 Bug Fixes
- Fix(auth): tenancy edits no longer kill member sessions ([5af3a9e](https://github.com/sislelabs/kuso/commit/5af3a9e9bbb3720cd2175d3b6bff35f97f1e5c7b))

## [0.22.14] — 2026-08-04

### 🐛 Bug Fixes
- Fix(canvas): non-prod tabs lost all service nodes + preview clones didn't replace bases ([370f434](https://github.com/sislelabs/kuso/commit/370f4343eb7b17349ab37cfd3417d59667ff9b81))

## [0.22.13] — 2026-08-02

### ✨ Features
- Feat(builds): show queue position on queued builds ([aaa631f](https://github.com/sislelabs/kuso/commit/aaa631fd6cc2c52e821dc2065909eb3acf53e199))

## [0.22.12] — 2026-08-01

### ✨ Features
- Feat(notify): per-project notification mute ([e2d13b8](https://github.com/sislelabs/kuso/commit/e2d13b86872c150f2b0b68e2438c7eaca6987b11))

### 🐛 Bug Fixes
- Fix(env): mount <svc>-secrets on env CRs so unified env writes reach pods ([8155745](https://github.com/sislelabs/kuso/commit/815574540a54c0dd2f2b1bddd3ba59ff0fc10ace))

## [0.22.11] — 2026-08-01

### 🐛 Bug Fixes
- Fix(namespaces): stamp project namespaces PSA baseline, not restricted ([949d646](https://github.com/sislelabs/kuso/commit/949d64617cf4498d27c9aa1b2191589ba7641cd6))

## [0.22.10] — 2026-08-01

### 🐛 Bug Fixes
- Fix(rbac): let kuso-server bind the managed-ns ClusterRole in new namespaces ([fcd82f5](https://github.com/sislelabs/kuso/commit/fcd82f5a690365b3c152b0bcd76e50704245f2c7))

## [0.22.9] — 2026-08-01

### 🐛 Bug Fixes
- Fix(projects): stop custom-namespace projects churning + un-deletable ([0968328](https://github.com/sislelabs/kuso/commit/09683280c355f44fa96bed0efc525640e9e1147c))

## [0.22.8] — 2026-08-01

### 🐛 Bug Fixes
- Fix(nav): hide the Cluster nodes pill from non-admins ([ab6c0d5](https://github.com/sislelabs/kuso/commit/ab6c0d58f11600437f57fe203baca70345d885ad))

## [0.22.7] — 2026-08-01

### 🐛 Bug Fixes
- Fix(settings): gate Cluster nodes behind admin like the server does ([325b3c4](https://github.com/sislelabs/kuso/commit/325b3c4fe3a563661396f41f367e2c2e62ac9b94))
- Fix(auth): log in by email, and actually auto-login after invite redeem ([cc39e67](https://github.com/sislelabs/kuso/commit/cc39e674aebd5fb07d80a7a836bf4d1b4fef73ec))

## [0.22.6] — 2026-08-01

### ✨ Features
- Feat(web): GitLab repo support in the service Source settings ([10577e4](https://github.com/sislelabs/kuso/commit/10577e46ecbd72d73c8f50e6fead8819a9c22720))
- Feat(cli): connect a service to a GitLab repo + token ([5826d07](https://github.com/sislelabs/kuso/commit/5826d07141d6eda23c720265717a5750487155bd))
- Feat(gitlab): build services from private GitLab repos (server) ([a9e1bbc](https://github.com/sislelabs/kuso/commit/a9e1bbc7d760bb9d5ac74f007e02608d6a21a0fe))

## [0.22.5] — 2026-07-31

### 🐛 Bug Fixes
- Fix(env): keep env-scoped addon clone conns on subscription filter; CLI unset via DELETE ([2a5ec76](https://github.com/sislelabs/kuso/commit/2a5ec76fa610de783fef2dceb8ec0c358cc20043))

## [0.22.4] — 2026-07-31

### Other
- Merge: one secret primitive — unified env value model + reveal ([27857ae](https://github.com/sislelabs/kuso/commit/27857ae5704edfaff45a4878aff91d01141dc4af))

### ✨ Features
- Feat(web): one secret primitive — remove secret toggle, unify save, reveal ([610a5b5](https://github.com/sislelabs/kuso/commit/610a5b58bb4675a28e8f3d012ac6f9c6177cbea4))
- Feat(cli): one secret primitive — env list --reveal + unified auto write ([7cf1d8d](https://github.com/sislelabs/kuso/commit/7cf1d8db92c3302dc30cf4f7b39104a95b5ef5c7))
- Feat(env): one secret primitive — unified write (auto storage) + reveal ([e8ef97f](https://github.com/sislelabs/kuso/commit/e8ef97fc6fb98d030b50539b1479c6a440d0c5dc))

## [0.22.3] — 2026-07-30

### 🐛 Bug Fixes
- Fix(previews): correct the reviewer PR comment — real version, no fake preview, no ops-domain leak ([66f3f15](https://github.com/sislelabs/kuso/commit/66f3f153023daaedac160a0cb8523054fb08af74))

## [0.22.2] — 2026-07-29

### 🐛 Bug Fixes
- Fix(netpol): remove registry-ingress policy — it breaks kubelet pulls under kube-router ([268b254](https://github.com/sislelabs/kuso/commit/268b254548ef100bc4200e0d5584ba5e69a621f9))

## [0.22.1] — 2026-07-29

### 🐛 Bug Fixes
- Fix(netpol): allow kuso-buildkitd ingress to the registry ([fe5c6b5](https://github.com/sislelabs/kuso/commit/fe5c6b5f9f31e0b73739c8e3793912eb56eee506))
- Fix(namespaces): retry the kuso-server RoleBinding stamp on transient failure ([13ca0c7](https://github.com/sislelabs/kuso/commit/13ca0c7600a7c4b3f36f2a84f6a83eef5e49dec8))

### 🧪 Tests
- Test(netpol): guard that registry ingress allows kuso-buildkitd ([51a7d06](https://github.com/sislelabs/kuso/commit/51a7d06f447c95c6ddd92ce5feb33f903a58ade3))

## [0.22.0] — 2026-07-29

### Other
- Merge: adversarial-review remediation (3 CRIT + 9 HIGH + 9 MED) ([b916c87](https://github.com/sislelabs/kuso/commit/b916c87f694fcce104835a37579adf2eb592b5bc))

### 🐛 Bug Fixes
- Fix(crons,scaledown): http-cron suspend, finalizer sweep, optional secretRef, deadline, in-flight guard ([5a49f38](https://github.com/sislelabs/kuso/commit/5a49f380900fa68442eb0dde7d7db311fd86a315))
- Fix: import secret-ref rewrite, empty-branch promotion, SSRF/timeout nits, tlsSecret omitempty ([0def840](https://github.com/sislelabs/kuso/commit/0def84079789aefc848b96848f1eab9842baa48e))
- Fix(updater,db): upgrade-path rollback, migration lock, CRD dry-run, minServer ([56d72ec](https://github.com/sislelabs/kuso/commit/56d72ec1d72673d9a86e5e8e9efab99a3ee31f49))
- Fix(web): error boundaries, modal focus trap, real diffs, silent-mutation toasts ([e5c97fc](https://github.com/sislelabs/kuso/commit/e5c97fc72d8e6758094e6d3c4bae6cbbf728331b))
- Fix(delete): reclaim secrets and PVCs so recreated resources don't inherit data ([81cfb2b](https://github.com/sislelabs/kuso/commit/81cfb2bff9299f5b3cf251ec1950585e7940b409))
- Fix(sleep): repair idle detection, replica restore, and excludePaths routing ([5b435f0](https://github.com/sislelabs/kuso/commit/5b435f0dd71e4225ca5f7fbd44129dd739f78f86))
- Fix(builds): keep production secrets out of preview builds; scope gh tokens ([ce46e1c](https://github.com/sislelabs/kuso/commit/ce46e1c06cbb32d6df39546b2242283000bfbf0b))
- Fix(projects): isolate new projects in their own namespace by default ([228c70e](https://github.com/sislelabs/kuso/commit/228c70e6f3f1ad1b0dd661c0447e5f5e16ee720c))
- Fix(mcp,compose): confirm gates, log-injection fencing, import fidelity ([7228fb1](https://github.com/sislelabs/kuso/commit/7228fb18fb5a4a42bb9c0356d287a04223b77184))
- Fix(crons): validate onFailure secretRef ownership ([281552f](https://github.com/sislelabs/kuso/commit/281552f06025d19c814a96045ddc7274037e8dff))
- Fix(sql-browser): close COPY TO PROGRAM RCE on addon Postgres ([79a8d46](https://github.com/sislelabs/kuso/commit/79a8d4643d4a0add4922f91743daa738154cb1a2))
- Fix(netpol): lock down the in-cluster registry to build pods only ([6b60a26](https://github.com/sislelabs/kuso/commit/6b60a26ecb6348ec28742ba37fdc3f2bc066a51a))
- Fix(rbac): stop custom roles forging instance-admin permissions ([29b5473](https://github.com/sislelabs/kuso/commit/29b5473a3f7c4a3baa9443cbe78ecee216967447))
- Fix(cli): confirmDestructive fails closed in non-interactive contexts ([936f94c](https://github.com/sislelabs/kuso/commit/936f94c418f9cae88923216f1d3853b2d071e798))

## [0.21.15] — 2026-07-26

### 🐛 Bug Fixes
- Fix(cli): add `cron edit-service` — service crons had no edit path ([c7e7484](https://github.com/sislelabs/kuso/commit/c7e748483bf835ab1636627c1b613ac6dad44ec5))

## [0.21.14] — 2026-07-26

### ✨ Features
- Feat(crons): pinImage opt-out + protect cron images from the sweep ([e23c492](https://github.com/sislelabs/kuso/commit/e23c4927a9956f15e1c46ab74f042698563076b7))

### 🐛 Bug Fixes
- Fix(runs): stop managed-secret placeholders shadowing the real secret ([ae0f73f](https://github.com/sislelabs/kuso/commit/ae0f73f03b7041467f84d27bbcfb3aa95aa7bde1))

## [0.21.13] — 2026-07-26

### 🐛 Bug Fixes
- Fix(builds): match cron spec.service on both FQN and short name ([75c29de](https://github.com/sislelabs/kuso/commit/75c29dee936d76cff4768e9ca701795925b84e76))

## [0.21.12] — 2026-07-26

### 🐛 Bug Fixes
- Fix(builds): repoint crons at the new image on every deploy ([a6bc837](https://github.com/sislelabs/kuso/commit/a6bc8370324c8f001894236012d08c6662821ea9))

## [0.21.11] — 2026-07-25

### 🐛 Bug Fixes
- Fix(cli): rollback env targeting, FTS docs, dead flags, paging ([da1deca](https://github.com/sislelabs/kuso/commit/da1deca566f55e5a124ec66583ab50c3ded69dbc))

## [0.21.10] — 2026-07-25

### 🐛 Bug Fixes
- Fix(operator,cli): placement panic, cron alerting, -o table, empty images ([043a52b](https://github.com/sislelabs/kuso/commit/043a52b42ae8a94450e1827355448937119439c4))

## [0.21.9] — 2026-07-25

### 🐛 Bug Fixes
- Fix(rbac): grant updater the RBAC it applies; stop shipping what it can't ([ac4a5d3](https://github.com/sislelabs/kuso/commit/ac4a5d3133a27907293470747cf0c3bc0891d5ef))

## [0.21.8] — 2026-07-25

### 🐛 Bug Fixes
- Fix(addons,projects): delete-exclude key, clone subscriptions, publicEnv propagation ([fd7dc7b](https://github.com/sislelabs/kuso/commit/fd7dc7ba1893fe8fd397b4dbefa8672b12aca274))
- Fix(redis-ha,rbac): sentinel readiness probe auth + updater RBAC gaps ([5d1b1e8](https://github.com/sislelabs/kuso/commit/5d1b1e8107ce4e94f30a08593d1834093e7dfe4a))

## [0.21.7] — 2026-07-25

### 🐛 Bug Fixes
- Fix(addons): stop a new addon's conn leaking into unsubscribed envs ([a2c0184](https://github.com/sislelabs/kuso/commit/a2c0184c0166c62ea38a2151fb8f6109548c705e))

## [0.21.6] — 2026-07-25

### 🐛 Bug Fixes
- Fix(platform): preview data leaks, env-literal drift, ref slugification ([50f6882](https://github.com/sislelabs/kuso/commit/50f6882732a31b6604095d892849f6b084d699c4))

## [0.21.5] — 2026-07-25

### 🐛 Bug Fixes
- Fix(canvas): filter services by env-group so clone services don't duplicate in prod ([30688a8](https://github.com/sislelabs/kuso/commit/30688a8140238082e8efa4887436c711337b5511))

## [0.21.4] — 2026-07-25

### 🐛 Bug Fixes
- Fix(env-group): stamp service label on cloned service (prod-canvas duplicate) ([3094073](https://github.com/sislelabs/kuso/commit/30940730df3b9d956a58c68bbb73767eb4edd7fc))

## [0.21.3] — 2026-07-24

### 🐛 Bug Fixes
- Fix(instance-addon): grant role privileges on public schema (PG15+) ([bb294ec](https://github.com/sislelabs/kuso/commit/bb294ec8ab8423ca2177b382fedb890f989d7daf))

## [0.21.2] — 2026-07-24

### 🐛 Bug Fixes
- Fix(env-group): clean up instance addon DB/role/secret on clone rollback + delete (review medium) ([d718feb](https://github.com/sislelabs/kuso/commit/d718feb8f73a7db8e3e6e9b6177ee2699f9a5c7e))
- Fix(env): restore spec.kind fallback in delete-guard (review low) ([d01f35f](https://github.com/sislelabs/kuso/commit/d01f35f5d89992f6ab46ef5d6456035faffdcadd))
- Fix(env): stop treating env-group clones as production (spec.kind overload) ([64c02e0](https://github.com/sislelabs/kuso/commit/64c02e007266679faea329b676ff0be99243f2c3))
- Fix(env-group): clone provisions instance-shared addons (THE crash fix) ([c152822](https://github.com/sislelabs/kuso/commit/c152822a471be942e89df6f3bd274ed536d44c97))

## [0.21.1] — 2026-07-23

### Other
- Merge: env-secret editor visibility + env-group clone secret fix ([b0c2a29](https://github.com/sislelabs/kuso/commit/b0c2a2941ebf5eefe9828e20582fe6788977aa75))

### ✨ Features
- Feat(env): CLI + web surface for managed-secret env vars ([870b991](https://github.com/sislelabs/kuso/commit/870b991f73eee308904a1f598613ffe0b72b3453))
- Feat(env): surface <service>-secrets keys as first-class env vars ([bf88c27](https://github.com/sislelabs/kuso/commit/bf88c2782bffce679dee0d1abe4f0255efc08113))

### 🐛 Bug Fixes
- Fix(env): release-review highs — clone secret survives churn + no silent delete ([dfad935](https://github.com/sislelabs/kuso/commit/dfad935eb6343d104d223efaa83724e794012dfe))
- Fix(env): enrich GET /env with managed-secret keys + nil-safe guard ([f5ac36b](https://github.com/sislelabs/kuso/commit/f5ac36bd8512550b2dea94bd93605861dc3d8690))
- Fix(env-group): clone carries the service's own managed secrets ([453b28d](https://github.com/sislelabs/kuso/commit/453b28dcbe92ccffa141604176a1dc7dfde85d8b))

## [0.21.0] — 2026-07-23

### Other
- Merge: Openship-inspired features + 50-finding platform-review fixes ([8589586](https://github.com/sislelabs/kuso/commit/85895867c22f91b34709cf9163e0dd5925bb89fe))

### ✨ Features
- Feat(addon): mysql restore env + web picker + docs ([bb69a3b](https://github.com/sislelabs/kuso/commit/bb69a3b29cb365caab363e7e2ee651b9268cddd2))
- Feat(addon): mysql validation/HA gating + backup CronJob + image tooling ([936405e](https://github.com/sislelabs/kuso/commit/936405e0b49d0f61b47b85fe440a499e0f10e694))
- Feat(addon): mysql kind chart template (statefulset/service/conn) ([71987de](https://github.com/sislelabs/kuso/commit/71987dedb23773d2416643c34954b148e81d5cf6))
- Feat(backup): mysql producer in registry ([a882793](https://github.com/sislelabs/kuso/commit/a8827937cadf8c92ecaf0faef29d892ea028f7f3))
- Feat(snapshot): apiv1 wiring + docs for snapshotBeforeDeploy ([5a9e901](https://github.com/sislelabs/kuso/commit/5a9e9016697fc73bfbfaeeceb61c162dd24af51a))
- Feat(snapshot): concrete pre-deploy snapshotter + main.go wiring ([b86c372](https://github.com/sislelabs/kuso/commit/b86c3722ea6d56eb3637e1730a47bad2fbbe5068))
- Feat(snapshot): record snapshot keys on release-failed build ([6defd88](https://github.com/sislelabs/kuso/commit/6defd880a8e1decf7431280595dc5abb8bb3f701))
- Feat(snapshot): Snapshotter seam + pre-deploy hook in build poller ([dee51c9](https://github.com/sislelabs/kuso/commit/dee51c94ce9814062ed8a64543e5c5417defb29f))
- Feat(snapshot): propagate snapshotBeforeDeploy service->env ([a9d09f4](https://github.com/sislelabs/kuso/commit/a9d09f4273793a2aa8339a1d3468edfe20c4cbc3))
- Feat(snapshot): add snapshotBeforeDeploy to service+env spec/CRD ([03651f9](https://github.com/sislelabs/kuso/commit/03651f96af0d7563ad1706b3e9f0e2fe6b700e2d))
- Feat(backup): kind-aware restore via producer registry ([1d1000c](https://github.com/sislelabs/kuso/commit/1d1000c21a454ec2805fde79b0ac7e6479b07c91))
- Feat(backup): mongodb backup CronJob branch + mongodb-tools/redis in image ([77abe50](https://github.com/sislelabs/kuso/commit/77abe503a425e95cc07bbe906d63e441fee5cdb9))
- Feat(backup): producer registry (postgres/redis/mongodb restore) ([e7e4a48](https://github.com/sislelabs/kuso/commit/e7e4a486be544865462a20c59220cffb26762f32))
- Feat(backup): verify sha256 manifest on restore, abort on mismatch ([c922f24](https://github.com/sislelabs/kuso/commit/c922f24f9b2ba654a7d419f5baa9acf84a45d75c))
- Feat(backup): write sha256 manifest beside pg/redis backups ([0632f47](https://github.com/sislelabs/kuso/commit/0632f471abcffd5bf8b19022914729e75054e4cf))
- Feat(backup): manifest type + package for integrity metadata ([369dedc](https://github.com/sislelabs/kuso/commit/369dedcc1fedca8dea679a2e5fda1bda6ca48034))
- Feat(cli): add 'kuso api' raw passthrough command with --jq ([f2f1bf9](https://github.com/sislelabs/kuso/commit/f2f1bf950b18f6c90e1d591bf82acf28a0016456))
- Feat(cli): body/path/method assembly for kuso api ([3dedd46](https://github.com/sislelabs/kuso/commit/3dedd462bd3f1846836e7733bcd75f05cd768bc0))
- Feat(cli): add KusoClient.Raw passthrough method ([d36a1a9](https://github.com/sislelabs/kuso/commit/d36a1a9c67378e17752b09fdf50b9e8c22e562de))

### 🐛 Bug Fixes
- Fix(backup): retention prune is best-effort under pipefail ([d0020fc](https://github.com/sislelabs/kuso/commit/d0020fc364421c32bb1fdeb7e85ddebcc2d05c3c))
- Fix(backup): pg_dump --clean --if-exists so restore lands on a populated DB ([643d0b4](https://github.com/sislelabs/kuso/commit/643d0b4517f7b27b37644dacb6c8c868d1d82e6c))
- Fix(projects): drift HPA-guard duplicate + project-name validation (P2/P3) ([7d0c01c](https://github.com/sislelabs/kuso/commit/7d0c01c8388586f97e34a8ddb96d56c32a7dea28))
- Fix(web+cli+mcp): contract + safety bugs (P1/P2/P3) ([220f96c](https://github.com/sislelabs/kuso/commit/220f96cf8712bb38d33867ef7585579287ca4dfa))
- Fix(reconcile+nodes): races and lifecycle state-machine gaps (P2/P3) ([e65f924](https://github.com/sislelabs/kuso/commit/e65f924b2fbdbed5761d55b637858d43a68708f8))
- Fix(operator): blast-radius + field-drop guards (P1/P2) ([2d247a2](https://github.com/sislelabs/kuso/commit/2d247a2e607cffcbce6a990a3afc156b1323fb90))
- Fix(security): authz gaps, SSRF, secret leaks, supply-chain (P1/P2/P3) ([53fae86](https://github.com/sislelabs/kuso/commit/53fae86d49d6c452a45c123b4ce045aa522bb8f7))
- Fix(backup): data-integrity hardening (7 P1 + S3 SSRF) ([95d52d9](https://github.com/sislelabs/kuso/commit/95d52d9d9bf85940a753c982dd7119df48b8aa7f))
- Fix(backup): exclude .manifest.json sidecars from backup list ([3d661b5](https://github.com/sislelabs/kuso/commit/3d661b5e81d1d690af3950e9d498bf5602302dec))

### 📝 Docs
- Docs: deep multi-agent platform review (50 verified findings) ([108c44e](https://github.com/sislelabs/kuso/commit/108c44ee7befb38940709cb128c49d6490607a94))
- Docs: implementation plans for pieces 4 (pre-deploy snapshot) + 5 (mysql kind) ([6e23a82](https://github.com/sislelabs/kuso/commit/6e23a82d9319a5f3273ed3af9b523bb6a10261c6))
- Docs(backup): piece 3 rollout note (registry + mongodb) ([a1636b0](https://github.com/sislelabs/kuso/commit/a1636b0e0684e6ba730634450e05ad7331c3d5e4))
- Docs: revise piece 3 (registry + mongodb, native dumps) + plan ([7f8f6b3](https://github.com/sislelabs/kuso/commit/7f8f6b30685f378bd042b006db344e25c472a191))
- Docs(backup): manifest/verify rollout note (piece 2) ([35f8898](https://github.com/sislelabs/kuso/commit/35f889875057778153993adf1413ecd5e00c94b9))
- Docs: implementation plan for backup manifest+verify (piece 2) ([3047dfb](https://github.com/sislelabs/kuso/commit/3047dfb12043b6e64cc90c747b8f4510824d0267))
- Docs(cli): document 'kuso api' raw passthrough in CLAUDE.md ([ab1ca7d](https://github.com/sislelabs/kuso/commit/ab1ca7dd54d53320169ac4728253a0586b9e3dd2))
- Docs: implementation plan for kuso api passthrough (piece 1) ([a09a66a](https://github.com/sislelabs/kuso/commit/a09a66a0d53cbb2e19fdc68167ed8c9ce70f8819))

## [0.20.2] — 2026-07-15

### Other
- DB browser: logical-database picker for multi-DB postgres addons ([1dfa744](https://github.com/sislelabs/kuso/commit/1dfa744a1c9c14aebecb0f64bf09e8f496f27320))

## [0.20.1] — 2026-07-15

### Other
- Map tlsSecret through the AddDomain + create-service HTTP handlers ([fcc5f46](https://github.com/sislelabs/kuso/commit/fcc5f46f9dde2bc14a16622e602d7bc36929ae16))

## [0.20.0] — 2026-07-15

### Other
- Wildcard hosts with pre-provisioned certs (kills the per-tenant LE ceiling) ([d51b0eb](https://github.com/sislelabs/kuso/commit/d51b0eb04d83c35d65a88d181f79410d96db6f5e))
- Branch-change propagation + platformApiEgress opt-in ([9cd22b1](https://github.com/sislelabs/kuso/commit/9cd22b1ee784cb0fe9f3341bbcb16a8f75e72722))

## [0.19.1] — 2026-07-14

### 🐛 Bug Fixes
- Fix(operator): addon backup CronJobs degrade gracefully without S3 config ([b1f2061](https://github.com/sislelabs/kuso/commit/b1f2061ffafc0e3ffe4b18c6a02c59732bcd8802))

## [0.19.0] — 2026-07-14

### 🐛 Bug Fixes
- Fix: review round — regressions found by post-fix code review ([96abf08](https://github.com/sislelabs/kuso/commit/96abf0807291651ac9d67b2c10b1622fd1e20433))
- Fix: platform review wave 2 — findings 9-12,17,18,30-36,39-43,47,48,51 ([7edcb75](https://github.com/sislelabs/kuso/commit/7edcb7583d06484236710ef913c6440e9eb25537))
- Fix: block control-plane secret injection via workload CRDs (finding 16) ([71b08b1](https://github.com/sislelabs/kuso/commit/71b08b1b4fb3f3f905485052593a16ba08aacbee))
- Fix: platform review wave 1 — findings 1-8,13-15,19-29,37,38,44-46,49-61 ([66b621f](https://github.com/sislelabs/kuso/commit/66b621fa211c31678d1332ae5fa625f28fae294a))
- Fix(cli): sync addon --kind list with the chart (valkey, mongodb, rabbitmq) ([d387bee](https://github.com/sislelabs/kuso/commit/d387bee07d71b359d535a6552a8476f9a688b44d))

### 📝 Docs
- Docs(readme): rewrite the root README ([ef459c4](https://github.com/sislelabs/kuso/commit/ef459c4ea6fa37c58ce26afbce8597560eed74f1))
- Docs: accuracy pass across docs/, sub-READMEs, and .claude/skills ([6e62c63](https://github.com/sislelabs/kuso/commit/6e62c6353dac93547d284339e9c054b064a7d654))
- Docs(skill): update kuso skill to v0.18.128 for operator agents ([17a6230](https://github.com/sislelabs/kuso/commit/17a62308640b8a630a7e68faf8393d9ccb1b5974))
- Docs(skill): clarify that push/merge to main auto-deploys ([e5c0bbd](https://github.com/sislelabs/kuso/commit/e5c0bbd09861df813e0d9219eceebd14d3214760))

## [0.18.128] — 2026-07-12

### 🐛 Bug Fixes
- Fix: close gaps found in adversarial review of the platform-review fixes ([350cb0f](https://github.com/sislelabs/kuso/commit/350cb0f40ddab3ef2398306df2caf29d001ec268))
- Fix: remaining platform-review findings (reliability, DX) ([024022b](https://github.com/sislelabs/kuso/commit/024022b61271bba407d0ec8370c90601d426ca74))
- Fix: platform-review findings (security, DX, scalability, UX) ([4ea744d](https://github.com/sislelabs/kuso/commit/4ea744d832a5052d7dc097b3dc124c0212ac56a7))
- Fix(builds): cancel builds for deleted/force-pushed refs instead of paging ([932ea05](https://github.com/sislelabs/kuso/commit/932ea05aee43cf936ec22b1ea88639b80d889834))
- Fix(server): archived build records carry a real FinishedAt ([8b27b9d](https://github.com/sislelabs/kuso/commit/8b27b9d84c9e8b2f11081135f2ff9e2f6c743fe1))

## [0.18.127] — 2026-07-09

### 🐛 Bug Fixes
- Fix: canvas latest-build badge survives the 24h build-CR retention sweep ([18c240d](https://github.com/sislelabs/kuso/commit/18c240db342450ee7691d68e6cffe81284518fa3))
- Fix(server): addon-event env refresh no longer re-leaks shared secrets ([368d918](https://github.com/sislelabs/kuso/commit/368d918332695a77d27752cbb6d2d0361f6f03b5))

## [0.18.126] — 2026-07-08

### ✨ Features
- Feat(web): show a cron's resolved runtime + add Sync image (#11) ([07140fc](https://github.com/sislelabs/kuso/commit/07140fcdaea5913b7bc1dd89cd9de54533798ad2))

## [0.18.125] — 2026-07-08

### ✨ Features
- Feat(web): TLS flip control on the addon Settings tab ([8f549d5](https://github.com/sislelabs/kuso/commit/8f549d57f8507f8300cbcd8fc69faf2a6c4be1d4))

### 🐛 Bug Fixes
- Fix(release): commit CHANGELOG.archive.md rotation with the version bump ([eeba4fa](https://github.com/sislelabs/kuso/commit/eeba4fa6dd8e7667d66f1bf11a84cd1b8d795509))

## [0.18.124] — 2026-07-07

### 🐛 Bug Fixes
- Fix(server): stop the image sweep bricking envs + stabilize envFromSecrets order ([edd7955](https://github.com/sislelabs/kuso/commit/edd79555bd2dc839e52b0f4efd285046988830cd))

### 🧹 Chores
- Chore: changelog archive rotation from v0.18.123 ship ([18c28d8](https://github.com/sislelabs/kuso/commit/18c28d827edbc414926cddcd920c35d5181acd83))

## [0.18.123] — 2026-07-07

### ✨ Features
- Feat: expose addon tls (postgres wire TLS) on the API, CLI, and kuso.yml ([66b55d5](https://github.com/sislelabs/kuso/commit/66b55d539df050867fb982225bfa543b302c689f))
- Feat(server): ClickHouse data browser (read-only) for the SQL surface (#10) ([f4d7d57](https://github.com/sislelabs/kuso/commit/f4d7d57482114c638cd1bc95d84357f96c931eb7))
- Feat(server): SQL query runner supports clickhouse addons (#9) ([472c36f](https://github.com/sislelabs/kuso/commit/472c36f2b29192174cb40c3beebdf224c8c4d9f9))
- Feat(cli): kuso db connect support for clickhouse addons (#8) ([321ed40](https://github.com/sislelabs/kuso/commit/321ed4027c85c99e1d98961b1fb733f611e990e4))

### 🐛 Bug Fixes
- Fix(server): preview DB clones carry spec.tls from the source addon ([2a3a1b0](https://github.com/sislelabs/kuso/commit/2a3a1b05c10fdaf8306b97f4dae93853dc7104c1))

## [0.18.122] — 2026-07-05

### Other
- Merge: CLI web-UI feature parity ([21e39ba](https://github.com/sislelabs/kuso/commit/21e39bafae701c81ee9ac9c4886be8f966f13650))

### ✨ Features
- Feat(cli): add addon placement, sql browser, diagnostics, backup settings, github/user/invite/notif commands ([4b23bdd](https://github.com/sislelabs/kuso/commit/4b23bddc9711195ac9c25a29ae051621005d1eb0))
- Feat(cli): instance-config pod-size CRUD, runpack list/delete, config reads ([1d684cd](https://github.com/sislelabs/kuso/commit/1d684cd9e1840810ddb90f4145963ea72ad8f4fd))
- Feat(cli): kuso role CRUD + wire 'kuso get roles' ([486b465](https://github.com/sislelabs/kuso/commit/486b4657a698bbdded347a0f6c27db47a935e38a))

### 🐛 Bug Fixes
- Fix(security): close three access-control gaps + move CI to pre-push ([2d25566](https://github.com/sislelabs/kuso/commit/2d25566777e8e461df6633c9b4520a05081631c2))
- Fix(registry-gc): set ttlSecondsAfterFinished so finished GC jobs self-reap ([c48bbc2](https://github.com/sislelabs/kuso/commit/c48bbc211ab3ef2352766b07bff3c9703d301f5b))

### 📝 Docs
- Docs: reflect CLI web-UI parity in CLAUDE.md + SKILL.md ([d088946](https://github.com/sislelabs/kuso/commit/d088946a5965bb9bfbb194c644f94c9ed60d1f4b))

### 🧹 Chores
- Chore: archive changelog for v0.18.121 ([8ea5e5d](https://github.com/sislelabs/kuso/commit/8ea5e5d5a5c4810490f44bbb42b9c6679f8b8f5c))

## [0.18.121] — 2026-07-04

### 🐛 Bug Fixes
- Fix(web): render release-failed builds as RELEASE FAILED, not UNKNOWN ([eedee62](https://github.com/sislelabs/kuso/commit/eedee6291e7acda63a213993df3f4930390ee7be))

### 🧹 Chores
- Chore: archive changelog for v0.18.120 ([f04085f](https://github.com/sislelabs/kuso/commit/f04085f3c499698e2f051455569cea08efba37fb))

## [0.18.120] — 2026-07-04

### ✨ Features
- Feat(github): build persistent envs on push to their tracked branch ([886904b](https://github.com/sislelabs/kuso/commit/886904b583d1d00253c8945dc4b46a101f79ff23))

### 🧹 Chores
- Chore: archive changelog for v0.18.119 ([4014170](https://github.com/sislelabs/kuso/commit/4014170c1a29d44bab4b0d76ca2ecf57ea1fb02e))

## [0.18.119] — 2026-07-04

### ✨ Features
- Feat(addons): direct on-demand backup download ([e354168](https://github.com/sislelabs/kuso/commit/e3541686ec97a419fd530a36d44a785648e74646))

## [0.18.118] — 2026-07-03

### Other
- Revert "fix(rbac): bundle managed-ns ClusterRole into crds.yaml so upgrades self-heal it" ([da5e60e](https://github.com/sislelabs/kuso/commit/da5e60e768ef47666ec60b687409acb6c8e184e1))

### 🐛 Bug Fixes
- Fix(db): actionable error when pods/portforward RBAC is stale ([9ab7c97](https://github.com/sislelabs/kuso/commit/9ab7c9700d5d9877d4f5c4c5f223035855ee60b4))

## [0.18.117] — 2026-07-03

### Other
- Revert "fix(rbac): self-heal managed-ns ClusterRole on boot (pods/portforward drift)" ([24fdd73](https://github.com/sislelabs/kuso/commit/24fdd73ebb4aafb3cb4dbdd9ae80c9eebe02e849))

### 🐛 Bug Fixes
- Fix(rbac): bundle managed-ns ClusterRole into crds.yaml so upgrades self-heal it ([482003b](https://github.com/sislelabs/kuso/commit/482003bb18ba5c4e195d35e119d71441c69aa318))

### 🧪 Tests
- Test(crd): refresh kusoruns golden for valueFrom (revert collateral) ([9e3c051](https://github.com/sislelabs/kuso/commit/9e3c0512933a4fda3220f6d748ffaefe58c6c92e))

## [0.18.116] — 2026-07-03

### 🐛 Bug Fixes
- Fix(rbac): self-heal managed-ns ClusterRole on boot (pods/portforward drift) ([51e5537](https://github.com/sislelabs/kuso/commit/51e553784c66859edef1d220947f253c4ff9068c))
- Fix(run): carry ${{ }} env aliases into run pods (DATABASE_URI drop) ([e3864c9](https://github.com/sislelabs/kuso/commit/e3864c96acb88f5828b3a5b62dcae9d0df446e28))

### 📝 Docs
- Docs(skill): update kuso skill to v0.18.115 + correct secret-set guidance ([ea37747](https://github.com/sislelabs/kuso/commit/ea377476a52783d580592d8e67bc7994b0011598))

## [0.18.115] — 2026-07-03

### 🐛 Bug Fixes
- Fix(marketplace): unify icon glyphs — consistent stroke weight, centering, rounded joins ([471d0d1](https://github.com/sislelabs/kuso/commit/471d0d10d1f3bb5bc5bb664f6d58cb510e13675e))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([c3d6708](https://github.com/sislelabs/kuso/commit/c3d6708d4ec532fd42c07a0455140254f4cf1ed3))

## [0.18.114] — 2026-07-03

### 🐛 Bug Fixes
- Fix(marketplace): stop caching stale icons (no-cache + cache-bust query) ([26e673d](https://github.com/sislelabs/kuso/commit/26e673d487a2d8fc38bc91725e9ca47a36e62651))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([c2b758b](https://github.com/sislelabs/kuso/commit/c2b758bf04cf18e29b0b4dd0d99b2d2ee4f0db2b))

## [0.18.113] — 2026-07-03

### 🐛 Bug Fixes
- Fix(marketplace): public icon route, real theme tokens, move entry to create-project flow ([45e1a57](https://github.com/sislelabs/kuso/commit/45e1a5796e5a41b2016647bba0cf11ab36afbebf))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([d3f27c4](https://github.com/sislelabs/kuso/commit/d3f27c466a8291cb2b53ce8bea3c188790441854))

## [0.18.112] — 2026-07-03

### ✨ Features
- Feat(server): run the imagerelease watcher under the singleton leader gate ([75fe358](https://github.com/sislelabs/kuso/commit/75fe3586f1a1c8bb3d78b58fa69340e27b07aad0))
- Feat(marketplace): real brand-colored app icons instead of placeholder squares ([e27fe8d](https://github.com/sislelabs/kuso/commit/e27fe8d3c54204401c353c7a740e2886dd638a47))
- Feat(imagerelease): watcher runs release hook + promotes image for runtime=image ([79f3fbd](https://github.com/sislelabs/kuso/commit/79f3fbd3859e44c8c7aa79629361ced5e625f58d))
- Feat(service): withhold runtime=image image into pendingImage when a release hook exists ([b647261](https://github.com/sislelabs/kuso/commit/b64726168f3e7e47dd17625ca36d5ad85f8c39d1))
- Feat(env): pendingImage field for withheld runtime=image release gating ([4a53d73](https://github.com/sislelabs/kuso/commit/4a53d73d3989c195b0c99528f614a1d60cbbdd01))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([aeb2378](https://github.com/sislelabs/kuso/commit/aeb237812a24f6d58df2a1621e0d25a2ca42f853))
- Docs(specs): image-path release trigger design ([33da981](https://github.com/sislelabs/kuso/commit/33da981622f4d81bb4188c13b1be318bb37d80e0))

### 🧪 Tests
- Test(kube): refresh CRD golden for pendingImage (+ pre-existing env-spec drift) ([40464cc](https://github.com/sislelabs/kuso/commit/40464cca9c7f446a3297d051f29bf9bf9a4af97c))

## [0.18.111] — 2026-07-03

### 🐛 Bug Fixes
- Fix(service): copy Release hook onto first production env in AddService ([b700dec](https://github.com/sislelabs/kuso/commit/b700dec95f9f54fd07cce4d6ff03e4a79ea0048f))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([6e4c921](https://github.com/sislelabs/kuso/commit/6e4c921daff0e10d1b7d72de660968655c9f9c60))

## [0.18.110] — 2026-07-03

### 🐛 Bug Fixes
- Fix(marketplace): plausible needs a DB migration release hook ([8005b2b](https://github.com/sislelabs/kuso/commit/8005b2b7156735fb0cfd22e3b17b2d40e3e2e701))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([9b6cd50](https://github.com/sislelabs/kuso/commit/9b6cd5051ad5cc448dd6eb69b5f939e70ad9f092))

## [0.18.109] — 2026-07-03

### 🐛 Bug Fixes
- Fix(addons): keep conn Secret on delete so re-add over a surviving PVC keeps the matching password ([f76b95f](https://github.com/sislelabs/kuso/commit/f76b95fb5028c33e3f225a8060d8acb76117bbb6))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([3f6e744](https://github.com/sislelabs/kuso/commit/3f6e744959fe54820d056f82e7dcc4508e5adf2b))

### 🧪 Tests
- Test(addons): assert conn Secret carries resource-policy=keep ([1ca0d7f](https://github.com/sislelabs/kuso/commit/1ca0d7f26d318a95cbad87f5d3c3089199c1ad51))

## [0.18.108] — 2026-07-03

### ✨ Features
- Feat(web): release-hook settings section + fix service-settings horizontal scroll ([8a9d01e](https://github.com/sislelabs/kuso/commit/8a9d01e42dad87b3673be5b0a7df2db62f733ced))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([48e6996](https://github.com/sislelabs/kuso/commit/48e6996868a85416b1a7b3353bac454246e0be68))

## [0.18.107] — 2026-07-03

### 🐛 Bug Fixes
- Fix(marketplace): live-smoke template fixes + hex64 generator ([9513f32](https://github.com/sislelabs/kuso/commit/9513f32fc1e3b7b1b72092acad36d5fe6448c52e))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([8bb0768](https://github.com/sislelabs/kuso/commit/8bb0768953504a396a321f2f78a3ee7ed5774fa8))

## [0.18.106] — 2026-07-03

### ✨ Features
- Feat(web): surface per-service securityContext in settings ([f8d0290](https://github.com/sislelabs/kuso/commit/f8d02905b1893e8dc6bb5bd59e5d07e9eddd81ad))
- Feat(spec): securityContext in kuso.yaml + apply wiring + uptime-kuma caps ([9ecf3c4](https://github.com/sislelabs/kuso/commit/9ecf3c4d0269dedb02e5ee4fb7c424d0b8da99a0))
- Feat(crd): securityContext schema on kusoservice + kusoenvironment ([bd2b482](https://github.com/sislelabs/kuso/commit/bd2b4822e2f39e9c0f09a0acdce4c6fd2e841cd0))
- Feat(chart): render opt-in container securityContext (caps.add + allowPrivilegeEscalation) ([2961ad6](https://github.com/sislelabs/kuso/commit/2961ad6afa22a6561fc14e66efea8dc48c59ae0e))
- Feat(service): propagate SecurityContext service→env ([1400965](https://github.com/sislelabs/kuso/commit/1400965306138e31720248c8186b99d3f76ac029))
- Feat(service): KusoSecurityContext type on service + env spec ([c4b0989](https://github.com/sislelabs/kuso/commit/c4b0989391c528d7a6c95d64580f2dfc8b5275e2))

### 🐛 Bug Fixes
- Fix(service): fire propagation on securityContext-only patch + drift indicator ([4f11bb4](https://github.com/sislelabs/kuso/commit/4f11bb420527188cabb3128fa4d9ebc647eaaaf6))
- Fix(cli): fetch-then-merge securityContext so a partial edit doesn't clobber the other field ([709b64b](https://github.com/sislelabs/kuso/commit/709b64bb4744fd12f580243d3a2783ded39ef6fc))
- Fix(service): copy SecurityContext (and Resources) onto first production env in AddService ([6a4fbe4](https://github.com/sislelabs/kuso/commit/6a4fbe4fbb7dca238520cf4c8e126721985a428a))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([dbd9be5](https://github.com/sislelabs/kuso/commit/dbd9be56701a562e6c4d0b6ef40eb5ff683fabfd))
- Docs(smoke): record marketplace setpriv/caps crash found on first live smoke ([f9c7b15](https://github.com/sislelabs/kuso/commit/f9c7b155bc7fe4ea346e2b31d94df64dd98cd254))

## [0.18.105] — 2026-07-02

### ✨ Features
- Feat(web): marketplace catalog page + deploy dialog + nav link ([862bc61](https://github.com/sislelabs/kuso/commit/862bc61512f07134a271ea147744bc8eafcca562))
- Feat(web): marketplace feature client + hooks ([6404a1f](https://github.com/sislelabs/kuso/commit/6404a1fe479f21b402a1b62fd959312937b2ef54))
- Feat(cli): kuso marketplace list/info/deploy ([4a7d350](https://github.com/sislelabs/kuso/commit/4a7d35037cb3f889e031bc07f9787e3250bfb78a))
- Feat(marketplace): v1 catalog — umami, n8n, vaultwarden, gitea, metabase, plausible, listmonk ([cb2ab6d](https://github.com/sislelabs/kuso/commit/cb2ab6d8b4e6d0429fd5a2e974d364ff49d9c4ae))
- Feat(marketplace): HTTP handler (list/get/icon/render) + mount ([8bbf272](https://github.com/sislelabs/kuso/commit/8bbf272f676c278fce5dab6a4195b2efea83cfde))
- Feat(marketplace): embedded catalog + first template (uptime-kuma) ([f1df96e](https://github.com/sislelabs/kuso/commit/f1df96eaf59959f2fa7fb8df7b308d8e9a78acea))
- Feat(marketplace): render engine — post-parse prompt substitution ([ec3df1f](https://github.com/sislelabs/kuso/commit/ec3df1fc97b5242a79c860480b2af2ad47401993))
- Feat(marketplace): manifest types + strict validation ([ccd6ae2](https://github.com/sislelabs/kuso/commit/ccd6ae20132ae2da4e6896c5bccb4600d03f7a5f))

### 🐛 Bug Fixes
- Fix(marketplace): gitea whole-string DB host ref + guardrail rejects composite refs ([f8b852e](https://github.com/sislelabs/kuso/commit/f8b852e297fa10f55bf868bfd35a74752c1ec002))
- Fix(web): surface apply errors + invalidate stale preview in deploy dialog ([c4015c4](https://github.com/sislelabs/kuso/commit/c4015c4640b358009f7aae3cc859bfe4a994a003))
- Fix(marketplace): add json tags to Manifest/Prompt so wire keys are lowercase ([1e92ecb](https://github.com/sislelabs/kuso/commit/1e92ecbd55ca996f81015cc8567ce035059c169d))
- Fix(marketplace): guard nil Entry in icon handler + cover Get/Icon ([a2d7f95](https://github.com/sislelabs/kuso/commit/a2d7f9543eb4a8bbc84676896255e8b3cae02fdb))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([5bdc708](https://github.com/sislelabs/kuso/commit/5bdc7089bd060f2ca244d0c94ece5cabbd44bd92))
- Docs(smoke): marketplace one-click deploy smoke steps ([7d5628d](https://github.com/sislelabs/kuso/commit/7d5628db03d9541970b570701dd9005f29c6b4aa))
- Docs(specs): marketplace — why not addon kinds; unified catalog surface ([1f019f7](https://github.com/sislelabs/kuso/commit/1f019f7514ae3b05fa9341cd94d58cce48565f92))
- Docs(specs): one-click app marketplace design ([f4cb979](https://github.com/sislelabs/kuso/commit/f4cb97941fbf1c37ecf6af4c6be869facb708322))

## [0.18.104] — 2026-07-02

### 🐛 Bug Fixes
- Fix(pkgupdates): keep sweeping stranded pods through a settle window ([7a1a83a](https://github.com/sislelabs/kuso/commit/7a1a83a95312466e0123d42ed514896b6abd24a5))

## [0.18.103] — 2026-07-02

### 🐛 Bug Fixes
- Fix(pkgupdates): finalize reboots promptly + reschedule stranded pods ([0753c2d](https://github.com/sislelabs/kuso/commit/0753c2d6c80bb796d500bca78c687419ed3bd838))

## [0.18.102] — 2026-07-02

### ✨ Features
- Feat(cli): accept bare node-label keys (valueless capability flags) ([c911023](https://github.com/sislelabs/kuso/commit/c911023df74d27daf2ca66dc9ceb19bb9d966785))

## [0.18.101] — 2026-07-02

### ✨ Features
- Feat(placement): support valueless node labels as capability flags ([7166a0b](https://github.com/sislelabs/kuso/commit/7166a0baacc27a634d4ad86a094daccf84660bdb))

## [0.18.100] — 2026-07-02

### 🐛 Bug Fixes
- Fix: bound addon memory, log growth, and activator wake budget ([8af0b16](https://github.com/sislelabs/kuso/commit/8af0b162fc142f865362259862e0b59af01a9c37))

## [0.18.99] — 2026-07-02

### 🐛 Bug Fixes
- Fix(security): harden fork previews, token revocation, build promotion, and RMW writes ([a488352](https://github.com/sislelabs/kuso/commit/a488352c72c55fc2e5031d1feeda2f357ead79d8))

## [0.18.98] — 2026-07-01

### ✨ Features
- Feat(web): best-in-class mobile incident experience ([9c96ee3](https://github.com/sislelabs/kuso/commit/9c96ee3b6a4317b6514a03383b4c55538d52f73a))

## [0.18.97] — 2026-07-01

### 🐛 Bug Fixes
- Fix(env): don't leak plaintext env values from UnsetEnvScopedVar ([e67bba7](https://github.com/sislelabs/kuso/commit/e67bba7be15f28b172d18f08aa79e683064ae0ad))

## [0.18.96] — 2026-07-01

### ✨ Features
- Feat(web): right-click context menu on project cards ([afceb20](https://github.com/sislelabs/kuso/commit/afceb2079b0080a298ee4a0d7cf96511bf0fbc3a))

## [0.18.95] — 2026-07-01

### Other
- Merge: README refresh + 12 high-severity review fixes ([d0a2f9e](https://github.com/sislelabs/kuso/commit/d0a2f9ea2596dcec09134c4080e1e7b88190736f))

### 🐛 Bug Fixes
- Fix: medium + low findings from full-system review (33 fixes) ([a5f8bac](https://github.com/sislelabs/kuso/commit/a5f8bac058fd16f6a708f6bd3e808468de8be784))
- Fix: 12 high-severity findings from full-system review ([daac9ba](https://github.com/sislelabs/kuso/commit/daac9ba2ee46d8b0eed497c064c8372897bfade6))

### 📝 Docs
- Docs(readme): stop/start, one-click GitHub App, health/remediation, activator ([bbe33b6](https://github.com/sislelabs/kuso/commit/bbe33b6b0e68effe66291fe7b6e61a75270045a7))

## [0.18.94] — 2026-07-01

### 🔨 Refactors
- Refactor(activator): restrained, editorial 404 (drop the maximalist version) ([b122cbb](https://github.com/sislelabs/kuso/commit/b122cbb2452fb2d977bf3bfe0b36fbd36dbf5689))

## [0.18.93] — 2026-07-01

### ✨ Features
- Feat(activator): creative "4∅4" not-found page ([a989308](https://github.com/sislelabs/kuso/commit/a9893081778c08e78b17a36476046762a996e7c0))

## [0.18.92] — 2026-07-01

### ✨ Features
- Feat(activator): branded "no service here" 404 for unmatched domains ([e1eef4e](https://github.com/sislelabs/kuso/commit/e1eef4e2951b877639a52fc7c1e58deb782d8984))

### 🐛 Bug Fixes
- Fix(release): roll kuso-activator in lockstep with kuso-server ([be2f939](https://github.com/sislelabs/kuso/commit/be2f939e10464597aec16f1486e37cba6db229a8))

## [0.18.91] — 2026-07-01

### ✨ Features
- Feat(stop): branded stopped page, project card stopped state, stop-whole-project ([c1dad8f](https://github.com/sislelabs/kuso/commit/c1dad8f070061f21ca4497d8c900d10743364999))
- Feat(onboarding): one-click GitHub App creation + install summary + doctor webhook check ([b5019cb](https://github.com/sislelabs/kuso/commit/b5019cb54aa9a0829b562a8d3d436174eb97812e))

## [0.18.90] — 2026-07-01

### ✨ Features
- Feat(cli,web): service stop/start surfaces ([2dc57f4](https://github.com/sislelabs/kuso/commit/2dc57f47d8b4bbe23882170fd420fed18a1dffd4))
- Feat(service): hard stop/start — pin to 0 replicas, no wake-on-traffic ([3e0bfad](https://github.com/sislelabs/kuso/commit/3e0bfad1865ab1eccc9007db3ce59f4f7c10bf39))

## [0.18.89] — 2026-06-28

### 🐛 Bug Fixes
- Fix(sql-browser): tables with enum columns wrongly shown read-only (no PK) ([1327228](https://github.com/sislelabs/kuso/commit/1327228ddf3ffb59f4f7982d9289821cd758a524))

## [0.18.88] — 2026-06-27

### 🐛 Bug Fixes
- Fix(web): clarify env-branch vs default-branch + drop no-op rollback chip ([2b63bb8](https://github.com/sislelabs/kuso/commit/2b63bb80403f16e2795a1817774f1e5b9a5d56a5))

## [0.18.87] — 2026-06-27

### Other
- Style(failures): gofmt build-detector test table ([a71e1eb](https://github.com/sislelabs/kuso/commit/a71e1eb4fb22c1170774a44403ceb73938f17bca))

### ✨ Features
- Feat(platform): health dashboard, build-hint card, truthful addon status ([0d5398e](https://github.com/sislelabs/kuso/commit/0d5398ebbe7bdc287212aa4ee1ec9312abd92798))
- Feat(platform): reconcile-health API + remediation + build-hint surfacing + CLI ([ee3cd76](https://github.com/sislelabs/kuso/commit/ee3cd764243385eafa67b79d8d33158a19f4fa3d))
- Feat(platform): failure-remediation + reconcile-health + remediator foundations ([ecb7f63](https://github.com/sislelabs/kuso/commit/ecb7f6384ef343fd222decc9c3e3587c5faeb47a))

## [0.18.86] — 2026-06-25

### ✨ Features
- Feat(cli): usage, audit, ssh-keys, notification feed + users/groups/invites/config ([88d1aec](https://github.com/sislelabs/kuso/commit/88d1aecb118c718fc3895d6c0335b8d5a4fca7c7))
- Feat(cli): node management + service wake/drift + env-scoped domains ([4d05a19](https://github.com/sislelabs/kuso/commit/4d05a191d1774ed4d3afa7c92a99a14c15bfcb6d))
- Feat(cli): addon public-tcp, secret reveal, and update commands ([a0070d0](https://github.com/sislelabs/kuso/commit/a0070d0aaa3ada3ec5492619bd7489a73ff9b9ca))

## [0.18.85] — 2026-06-25

### 🐛 Bug Fixes
- Fix(addons): drop immutable VCT annotation that broke all addon helm upgrades ([99bad5b](https://github.com/sislelabs/kuso/commit/99bad5bb960cb23be911d01393c6f18bda15218a))

## [0.18.84] — 2026-06-25

### 🧪 Tests
- Test(httpx,placement): pin SSRF guard + placement matcher contracts ([6e9d826](https://github.com/sislelabs/kuso/commit/6e9d826131c754a643c13a886338ff1a9d00fbf0))

## [0.18.83] — 2026-06-25

### ✨ Features
- Feat(cli,obs,ux): env-group/grant CLI, run cancel/rm, build --follow, verb-aware parity, addon-crash + prev-logs, projects memo ([a0a5252](https://github.com/sislelabs/kuso/commit/a0a5252f7fd7de15abec15e52a42fcaffb7aaf81))

## [0.18.82] — 2026-06-25

### ✨ Features
- Feat(ux,perf): pre-build holding state, build deadline, HTTP liveness, OOM classify, drift cache, CLI+UI gaps ([09eae3a](https://github.com/sislelabs/kuso/commit/09eae3a28e9591795fa5b7d65c25eeeff41ac34f))

### 🐛 Bug Fixes
- Fix(db): grant pods/portforward RBAC + stop relaying WS error frames as TCP data ([457c5d7](https://github.com/sislelabs/kuso/commit/457c5d7af73f4ce45262c5c5fcb27cd46cb71fa4))

## [0.18.81] — 2026-06-24

### 🐛 Bug Fixes
- Fix(builds,envs,addons): stuck-build timeout, promote CAS, token+PVC leaks, env-editor round-trip ([b0451f7](https://github.com/sislelabs/kuso/commit/b0451f7db9152ca5dfda961ea5a237e5fa5977c4))

## [0.18.80] — 2026-06-24

### 🐛 Bug Fixes
- Fix(envs): per-env DB isolation, TLS-secret + clone-PVC cleanup on delete ([eda71d5](https://github.com/sislelabs/kuso/commit/eda71d52874929ba9de00393ac8b626438a9e2d0))

## [0.18.79] — 2026-06-24

### 🐛 Bug Fixes
- Fix(public-tcp): grant operator traefik RBAC + declutter the public-URL UI ([a7f79dd](https://github.com/sislelabs/kuso/commit/a7f79dd4068c916239e1c983828aa79f0be4446e))

## [0.18.78] — 2026-06-24

### 🐛 Bug Fixes
- Fix(env): per-env clone NAME suffix + canvas shows only the env's own addons ([f482405](https://github.com/sislelabs/kuso/commit/f482405d4ede628b4c3b35a4f2c10897a2993333))

## [0.18.77] — 2026-06-23

### Other
- Merge: per-environment addon provisioning (kuso environment add gives new envs their own DB/redis/s3) ([b018b1c](https://github.com/sislelabs/kuso/commit/b018b1cd8a8cc976ce2e3c271c6539ccc360422a))

### ✨ Features
- Feat(env): kuso environment add provisions per-env addons by default ([ebd8088](https://github.com/sislelabs/kuso/commit/ebd8088e15e1130c013a09fad45021138d118c91))
- Feat(previewdb): generalize PR clone path into env-scope-keyed EnsureEnvAddons ([198ba80](https://github.com/sislelabs/kuso/commit/198ba8071be63988d79d3dedc7fffc79d59fcc6a))

### 🐛 Bug Fixes
- Fix(cli): don't dump usage (or double-print) on runtime errors (#6) ([9a167fd](https://github.com/sislelabs/kuso/commit/9a167fd82025a035903f94e30e020af6cc5db023))

## [0.18.76] — 2026-06-22

### ✨ Features
- Feat(service): inline rename in header + display name in build notifications ([3492d16](https://github.com/sislelabs/kuso/commit/3492d1641e1486ab9b3251701f2a27ec094c5b34))

## [0.18.75] — 2026-06-18

### 🐛 Bug Fixes
- Fix(runs): kuso run inherits the service's configured env vars ([a51eb4c](https://github.com/sislelabs/kuso/commit/a51eb4c7aa27f53a0bdf7d4f09f5ebf973fb98ba))
- Fix(release): commit deploy/kuso-activator.yaml on release; correct its tag ([b280d6f](https://github.com/sislelabs/kuso/commit/b280d6f996e6e5e5a386b4091feb9f32713e4664))

## [0.18.74] — 2026-06-17

### 🐛 Bug Fixes
- Fix(scale-to-zero): activator as direct backend; fix cold-start dial races ([2569ced](https://github.com/sislelabs/kuso/commit/2569ced9efe7f4d7939e37d144c0dc15b966ed6a))

## [0.18.73] — 2026-06-17

### ✨ Features
- Feat(scale-to-zero): activator proxy + idle detector for sleep services ([ca6f73a](https://github.com/sislelabs/kuso/commit/ca6f73ab1c4a686ad5341547ec2da2f85a77e3cc))
- Feat(cli): payload template — external-secrets guidance + redis addon + apply-safe comments ([0ccf017](https://github.com/sislelabs/kuso/commit/0ccf0178497014128433cbe546fdd4781286a0f3))
- Feat(auth): configurable + disable-able session lifetime ([a8e1a1e](https://github.com/sislelabs/kuso/commit/a8e1a1e5cb18be28b11ca08eb07aca7e3b6ec2e1))

### 🐛 Bug Fixes
- Fix(spec): generated-secret export round-trip + shadow-guard on generate ([e0fb96f](https://github.com/sislelabs/kuso/commit/e0fb96fdebe404621bc20b44c145e7883768a057))

### 🧪 Tests
- Test(kube): regenerate kusoenvironments CRD golden for publicEnv ([7ac6e03](https://github.com/sislelabs/kuso/commit/7ac6e034ec81540da8d9e44004ff6127d556c521))

## [0.18.72] — 2026-06-14

### 🐛 Bug Fixes
- Fix(install): pgbouncer pg_hba md5 + missing publicEnv on env CRD — two fresh-install blockers ([792d826](https://github.com/sislelabs/kuso/commit/792d826f0554e5e6b25fd2dff0928d337d281b8e))
- Fix(postgres): store kuso role as md5 so pgbouncer auth works on fresh install ([4a67fa4](https://github.com/sislelabs/kuso/commit/4a67fa4b8d303d8f530b9b5fdb8c112444527168))

## [0.18.71] — 2026-06-14

### ✨ Features
- Feat(cli): kuso init --template payload ([6c973bf](https://github.com/sislelabs/kuso/commit/6c973bf1903df0e4661540328e51a151a8505527))
- Feat(spec): build-time env as a CRD field (buildArgs + publicEnv) ([7f2262c](https://github.com/sislelabs/kuso/commit/7f2262c94f39f9edf1171df04a62d41b4122f921))
- Feat(spec): generated secrets in kuso.yml ({generate: hex32}, generate-once) ([7878719](https://github.com/sislelabs/kuso/commit/7878719cfc83f0eaa5bc8e30110b2a8a4d14f3de))
- Feat(mcp): deploy tools — apply, build, set_env, set_secret, logs, status ([d7b85c3](https://github.com/sislelabs/kuso/commit/d7b85c38326d7408bd9c2e0504e5ecb0ecb0f063))
- Feat(spec): expose release hook in kuso.yml (apply + create + export) ([ef424ed](https://github.com/sislelabs/kuso/commit/ef424ed768398ea3cbe554035fb5a62b9ff76a52))

### 🐛 Bug Fixes
- Fix(install): bump stale KUSO_SERVER_VERSION default + stop it drifting ([e5521eb](https://github.com/sislelabs/kuso/commit/e5521eb0d51768dc179944fda1eb28f06ef90230))

### 🧪 Tests
- Test(kube): regenerate CRD schema goldens for buildArgs/publicEnv/dockerfile ([8f98704](https://github.com/sislelabs/kuso/commit/8f9870467de8b780a50bb52cf4564699764851dc))

## [0.18.70] — 2026-06-14

### 🐛 Bug Fixes
- Fix(install): apply kusoruns CRD so the operator doesn't crashloop ([c36e6e7](https://github.com/sislelabs/kuso/commit/c36e6e7a897cb9e8a9a112823c3f31a1210729eb))
- Fix(release): stop dangling-operator-pin when operator image isn't rebuilt ([388a1d9](https://github.com/sislelabs/kuso/commit/388a1d9a487e2899c722680666e00b66a054aa18))
- Fix(drift): stop reporting per-env domain divergence as pending changes ([911dc28](https://github.com/sislelabs/kuso/commit/911dc28285b8d2616358cd51a96cf6bf11a11835))
- Fix(hpa): scaleUp stabilization 60s->120s to ride out rollout metric gaps ([4145dd0](https://github.com/sislelabs/kuso/commit/4145dd05590241002757c224a7ba0d669baba574))

## [0.18.69] — 2026-06-11

### ✨ Features
- Feat(services): expose custom Dockerfile-path field in the UI ([3129c0e](https://github.com/sislelabs/kuso/commit/3129c0e4a27b2a7873f2e6269f469a840e5f7b85))

## [0.18.68] — 2026-06-11

### ✨ Features
- Feat(addons): add MongoDB, RabbitMQ, and Valkey addon kinds ([62afa76](https://github.com/sislelabs/kuso/commit/62afa7634c934e0e5d1ce98e0e7353a90081df9a))

### 🐛 Bug Fixes
- Fix(env): unset now propagates to envs (drop orphaned inherited vars) ([b0a261f](https://github.com/sislelabs/kuso/commit/b0a261f631aa549996aa7da14d211ede7cefc638))

## [0.18.67] — 2026-06-11

### ✨ Features
- Feat(addons): per-addon postgres TLS opt-in (spec.tls) ([42c7b27](https://github.com/sislelabs/kuso/commit/42c7b272722e3ef32fe4855bf2f5177c2ab9c369))
- Feat(cli): kuso project addon list/subscribe/unsubscribe ([5934b87](https://github.com/sislelabs/kuso/commit/5934b878b00da7dfeb130e6e183dd88f9cb8d9ef))

### 🐛 Bug Fixes
- Fix(addons): restore redpanda to the add-addon catalog + canvas icon ([ba233d0](https://github.com/sislelabs/kuso/commit/ba233d07a26f6261cc770463603018e8f3a71185))

## [0.18.66] — 2026-06-11

### 🐛 Bug Fixes
- Fix(addons): postgres addon serves plaintext, conn uses sslmode=disable ([bffc980](https://github.com/sislelabs/kuso/commit/bffc980e24b75f06ad560db488cd601ff71ad75d))

## [0.18.65] — 2026-06-11

### 🐛 Bug Fixes
- Fix(jobs+hpa): carry valueFrom into release/preview Jobs; tame HPA scaling ([1fb2972](https://github.com/sislelabs/kuso/commit/1fb2972fec290039f61a4a398b4183180b7df736))
- Fix(cli): decode the wrapped {values:{...}} addon secret in db connect ([4f07963](https://github.com/sislelabs/kuso/commit/4f07963269b2755b7a1e76e9e8906f7680c6716e))

## [0.18.64] — 2026-06-11

### 🐛 Bug Fixes
- Fix(notify): show the live-app link for auto-host services on build success ([f64c566](https://github.com/sislelabs/kuso/commit/f64c56631a6be5262abfbf1f03161a93deb93336))

## [0.18.63] — 2026-06-11

### ✨ Features
- Feat(incidents): per-project opt-in for the incident agent ([6f253d8](https://github.com/sislelabs/kuso/commit/6f253d8c5d9fff2452b6e00fc6cc0dd40fac91e0))

### 🐛 Bug Fixes
- Fix(github): tolerate App-install redirect on the OAuth callback ([b80d55b](https://github.com/sislelabs/kuso/commit/b80d55bdebc14c52e80dcef56f6a1ab089ba4928))
- Fix(addons): postgres conn uses sslmode=no-verify so node apps connect ([4b8efe3](https://github.com/sislelabs/kuso/commit/4b8efe31bd019e25766e1050ece4e335c1318323))

## [0.18.62] — 2026-06-11

### ✨ Features
- Feat(github): make adding another org a first-class action ([eec2329](https://github.com/sislelabs/kuso/commit/eec23295e99c9b4030510517cd8d4a2d374339d5))

## [0.18.61] — 2026-06-11

### 🐛 Bug Fixes
- Fix(security): close auth/WS gaps, secret RMW races, and env-override loss ([c0ead7e](https://github.com/sislelabs/kuso/commit/c0ead7e8ae19ce245f3a952aa7a0089de9873746))

## [0.18.60] — 2026-06-11

### 🐛 Bug Fixes
- Fix(incidents): keep the Claude Code token fresh (it expires ~daily) ([24877cd](https://github.com/sislelabs/kuso/commit/24877cd0b78b8b57d7bb7fc1827a3f3046cd9335))

## [0.18.59] — 2026-06-10

### ✨ Features
- Feat(incidents): settings page to enable + configure the incident agent ([39e6493](https://github.com/sislelabs/kuso/commit/39e649398fc55d977e286ed7e4f45b992165ee7c))

### 📝 Docs
- Docs(spec): incident-agent settings page design ([e80be44](https://github.com/sislelabs/kuso/commit/e80be445a16b8e7a6c3d9146aa40e4e9c44e09e9))

## [0.18.58] — 2026-06-10

### ✨ Features
- Feat(incidents): implement-phase graceful no-repo + clone-only plumbing test ([cf95d37](https://github.com/sislelabs/kuso/commit/cf95d3716522b3cc06699d549f20db87bffded41))

## [0.18.57] — 2026-06-10

### 🐛 Bug Fixes
- Fix(incidents): server honors ?state= filter; bot list-envelope; manifest no longer clobbers channel id ([9a205a1](https://github.com/sislelabs/kuso/commit/9a205a1c25ba564c9cae48c470efa6c0b6d77585))

## [0.18.56] — 2026-06-10

### 🐛 Bug Fixes
- Fix(incidents): live-e2e fixes — KUSO_TOKEN optional, Service :80, CLI list envelope ([059a70f](https://github.com/sislelabs/kuso/commit/059a70f61f4184be4f52f9e5c491f292f6cd7d19))

## [0.18.55] — 2026-06-10

### Other
- Build(incidents): make targets for agent + bot images; pin bot deploy to v0.18.55 ([76d3f9a](https://github.com/sislelabs/kuso/commit/76d3f9a5a8e49858b888cecee8889c8bd6e7009a))

### ✨ Features
- Feat(incidents): autonomous incident-response agent ([17d771b](https://github.com/sislelabs/kuso/commit/17d771be1afc8566943eec365187cf656f5d1b04))

### 📝 Docs
- Docs(spec): autonomous incident-response agent design ([1bc8f48](https://github.com/sislelabs/kuso/commit/1bc8f483d2ed46eb453c26cb7671964f508bdb55))

## [0.18.54] — 2026-06-10

### 🐛 Bug Fixes
- Fix(audit): use Postgres $N placeholders, not SQLite ? ([e552ec4](https://github.com/sislelabs/kuso/commit/e552ec44b7a3224b015af18e6493309cf230bce5))

## [0.18.53] — 2026-06-10

### ✨ Features
- Feat(addons): data browser/editor on the postgres SQL tab ([84e2e8c](https://github.com/sislelabs/kuso/commit/84e2e8c35fb3d027413268b522ea3114705617d7))

## [0.18.52] — 2026-06-10

### 🐛 Bug Fixes
- Fix(pkgupdates): parse drain pod-list with jq, not fragile awk ([bc85716](https://github.com/sislelabs/kuso/commit/bc857167167615b4dc9a5176b75c9204d683522a))

### 📝 Docs
- Docs(pkg-probe): note eviction RBAC is core-group, not policy (verified live) ([a5bf777](https://github.com/sislelabs/kuso/commit/a5bf777e0ecbebb90c562c166625d0495d7904c9))

## [0.18.51] — 2026-06-10

### ✨ Features
- Feat(pkgupdates): daily aggregated update notification + rolling node drain ([d2727e4](https://github.com/sislelabs/kuso/commit/d2727e4e28a7612465f02bfcc2cc855f312b28f0))

## [0.18.50] — 2026-06-09

### 🐛 Bug Fixes
- Fix(cli): kuso upgrade falsely reported "timed out after 15m" on success ([2405127](https://github.com/sislelabs/kuso/commit/24051272d6f5cb128c683c29ad79c96cd8d3bc6f))

## [0.18.49] — 2026-06-09

### 🐛 Bug Fixes
- Fix(addons): emit DIRECT_URL conn key so Prisma migrations skip the pooler ([c9ce846](https://github.com/sislelabs/kuso/commit/c9ce84615e876a61a6ed05566cf9c611eef983e4))

## [0.18.48] — 2026-06-08

### ✨ Features
- Feat(deploy): allow command override for any runtime, not just worker ([545677a](https://github.com/sislelabs/kuso/commit/545677a7a6bffb9274967e3c601c0c59b0b1e4b5))
- Feat(builds): custom Dockerfile filename per service ([c542e9c](https://github.com/sislelabs/kuso/commit/c542e9ce7c1a37f489794ae87f480e3c5ac367ce))
- Feat(addons): redpanda (Kafka) addon kind ([07906db](https://github.com/sislelabs/kuso/commit/07906db6371a0529301a1882a2e2ce2355af1d42))
- Feat(import): docker-compose → kuso import (CLI + web) ([115c398](https://github.com/sislelabs/kuso/commit/115c3989d1e29c455c169e9217498a4ecdfa9e4c))

### 🐛 Bug Fixes
- Fix(rbac): grant kuso-server get/list services (node-bootstrap registry lookup) ([96b1c50](https://github.com/sislelabs/kuso/commit/96b1c50ea2cd529919db7837f4d85d4c2e1afeab))
- Fix(nodejoin): auto-wire in-cluster registry on joining nodes ([2b6687d](https://github.com/sislelabs/kuso/commit/2b6687dde4d78fb0532184ff41a592a8f006c598))
- Fix(nodejoin): drop 'set +o history' — dash aborts on it ([0e94249](https://github.com/sislelabs/kuso/commit/0e94249a23c4272fea845f8baba527cf7320c6b5))
- Fix(addons): clickhouse pass CLICKHOUSE_PASSWORD to container env ([44fe3c7](https://github.com/sislelabs/kuso/commit/44fe3c7936a4824436325b06aa0a6d07063a732f))
- Fix(migrate): normalize Coolify base_directory + dedupe/filter env vars ([968e799](https://github.com/sislelabs/kuso/commit/968e799e3298f877952427f0acff01da26fd9be3))
- Fix(crd): drop propertyNames from kusobuilds.buildEnv (unbreaks apply) ([2ae03ef](https://github.com/sislelabs/kuso/commit/2ae03ef3c8a780a0b5237401bc0486fed492b276))
- Fix(security): validate spec.dockerfile against shell-injection ([d6694c7](https://github.com/sislelabs/kuso/commit/d6694c7d13e9c870854c9d2b2a722383cdb3b2af))
- Fix(addons): clickhouse writable users.d (non-root entrypoint rewrite) ([f042392](https://github.com/sislelabs/kuso/commit/f042392227ca3e0d1cbae5d15d96a0b111895098))
- Fix(addons): redpanda rpc-addr binds 0.0.0.0, advertises service DNS ([f80d032](https://github.com/sislelabs/kuso/commit/f80d0327013f50c7abbecfe4606096b3051dd68e))
- Fix(addons): redpanda writable /etc/redpanda + HOME (non-root) ([d806227](https://github.com/sislelabs/kuso/commit/d806227faad17d2405d9f829003cbc6d251e6f70))
- Fix(addons): run redpanda via image entrypoint (rpk), not raw binary ([67dcdd6](https://github.com/sislelabs/kuso/commit/67dcdd639274fbeaec152f30b1ed1e3fd6f21a11))
- Fix(addons): redpanda args as separate argv tokens ([b43dd14](https://github.com/sislelabs/kuso/commit/b43dd146a86122202927f2716033478738fa9f39))
- Fix(addons): redpanda args must be one flag+value string each ([ff4a98f](https://github.com/sislelabs/kuso/commit/ff4a98f2c504a557800b3713d4c27833dbd9375c))
- Fix(crd): add redpanda to KusoAddon spec.kind enum ([5bc4a23](https://github.com/sislelabs/kuso/commit/5bc4a236ca44e6e2b776a26d397919671d582ac5))
- Fix(import): map only implemented addon kinds + correct conn URL key ([e7319b5](https://github.com/sislelabs/kuso/commit/e7319b5ebb79e377e2ddb876abd21979335d1a73))

### 📝 Docs
- Docs(nodejoin,skill): registry wiring, KUSO_K3S_URL, firewall ports + v0.18 features ([6358919](https://github.com/sislelabs/kuso/commit/6358919576444b97c249b903b28cd3f6cf3c123f))
- Docs(import): docker-compose → kuso import design spec ([3ad9f7b](https://github.com/sislelabs/kuso/commit/3ad9f7b820920eebab1c4ad5f1057bc307dadd11))

## [0.18.33] — 2026-06-04

### 🐛 Bug Fixes
- Fix(crd): align volume schema field names with KusoVolume (sizeGi/accessMode) ([5b6588b](https://github.com/sislelabs/kuso/commit/5b6588b562aafe862e7d20dfbd77a37d044742dd))

## [0.18.32] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): nixpacks build-env values with spaces no longer break the build ([54bb12b](https://github.com/sislelabs/kuso/commit/54bb12be00cc303134178c80adc1d9be3adf742f))

## [0.18.31] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): pass build-time env to raw-Dockerfile builds as build-args ([82e4407](https://github.com/sislelabs/kuso/commit/82e440774c47770d554dfae797b38586e2ff64b8))

## [0.18.30] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): don't inject NODE_ENV (and runtime-only keys) into the build ([aff735b](https://github.com/sislelabs/kuso/commit/aff735b13e2e11378025896f1b2e9fbb0fd95e41))

## [0.18.29] — 2026-06-04

### ✨ Features
- Feat(projects): per-user starring + folders + equal-height cards ([6f18994](https://github.com/sislelabs/kuso/commit/6f18994fee77699944e9202ae6cd2c8693404a01))

## [0.18.28] — 2026-06-04

### 🐛 Bug Fixes
- Fix(env): explicit per-env override marker stops stale seeds shadowing service ([f4ebacb](https://github.com/sislelabs/kuso/commit/f4ebacb5f9ae93e50c0c2c2b76836d62c29f22b4))

## [0.18.27] — 2026-06-04

### 🐛 Bug Fixes
- Fix(ui): project card domain falls back to detected frontend's default host ([8b7c893](https://github.com/sislelabs/kuso/commit/8b7c8938450c2ffdd590b9ee89c0d5113bcf9072))

## [0.18.26] — 2026-06-04

### 🐛 Bug Fixes
- Fix(netpolicy): allow project egress to the cluster-DB pooler/PG ([c541675](https://github.com/sislelabs/kuso/commit/c541675384b30d61d11173d10b844c599774568b))

## [0.18.25] — 2026-06-04

### 🐛 Bug Fixes
- Fix(env): stale unresolved ${{ }} literal is not a per-env override ([a0f5954](https://github.com/sislelabs/kuso/commit/a0f5954bab7da4f87d9e9d0565ecb86dd5d4a200))

## [0.18.24] — 2026-06-04

### 🐛 Bug Fixes
- Fix(apply): resolve ${{ addon.KEY }} refs in pending mode (kuso apply) ([695cfad](https://github.com/sislelabs/kuso/commit/695cfad5cda67bf1c0a4a591394886be6fa52ecc))

## [0.18.23] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): export NIXPACKS_* build-env into nixpacks process env (toolchain selection) ([bc0fb52](https://github.com/sislelabs/kuso/commit/bc0fb520c0e9e9bcadb27f4d7f89f635928059f5))

## [0.18.22] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): pass build-time env to nixpacks --env (toolchain keys read at plan time) ([927d87a](https://github.com/sislelabs/kuso/commit/927d87a9f42f99d3cc31d40ab0263d6bc5080489))

## [0.18.21] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): inject build-time env in the REAL renderer (buildcontroller, not the dead chart) ([fa28e2b](https://github.com/sislelabs/kuso/commit/fa28e2b00703dd8af89b632655900abd26c3ecf2))

## [0.18.20] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): validate build-env keys (command-injection hardening) ([e3236b5](https://github.com/sislelabs/kuso/commit/e3236b5bb3697effb451c57fdd573ad2f54cce19))

## [0.18.19] — 2026-06-04

### ✨ Features
- Feat(builds): build-time env injection (resolve service env → bake into image) ([27290cd](https://github.com/sislelabs/kuso/commit/27290cdcff7b7e62fc3ec98f38f2595274886d1d))

### 🧹 Chores
- Chore: gitignore migration/ workdir (holds plaintext secrets) ([3d5bf23](https://github.com/sislelabs/kuso/commit/3d5bf23074d430c00d0bba29b5bb626179ac8e5f))

## [0.18.17] — 2026-06-04

### ✨ Features
- Feat(cluster-db): shared auth_query PgBouncer in front of the cluster Postgres ([a56b6d4](https://github.com/sislelabs/kuso/commit/a56b6d4b1a5414b9e5e3fa495f8c2e913ccd2d12))

## [0.18.16] — 2026-06-04

### ✨ Features
- Feat(settings): unify cluster database + instance-addons into one page ([9f4da38](https://github.com/sislelabs/kuso/commit/9f4da38d85bc787043684e738cf0e9ab2bd71f0a))

## [0.18.15] — 2026-06-04

### 🐛 Bug Fixes
- Fix(cluster-db): valid RFC-1123 name for the cluster PG addon + reserve kuso- prefix ([408f9ae](https://github.com/sislelabs/kuso/commit/408f9aeac472d9f74435a51f85a38c52a3ab2a33))

## [0.18.14] — 2026-06-04

### 🐛 Bug Fixes
- Fix(previews): wait for the env image before migrating (image-after-seed race) ([92aa16a](https://github.com/sislelabs/kuso/commit/92aa16ae3fb1a5417fabcecb69a1b73832fc2bc7))

## [0.18.13] — 2026-06-04

### 🐛 Bug Fixes
- Fix(previews): dedupe redundant seed+migrate jobs per reopen ([2dbe7d9](https://github.com/sislelabs/kuso/commit/2dbe7d9e22578115a06d3226bf1747073ee6db36))

## [0.18.12] — 2026-06-02

### 🐛 Bug Fixes
- Fix(previews): rewrite in-cluster service DNS so preview frontend SSRs its OWN API ([e05ab8b](https://github.com/sislelabs/kuso/commit/e05ab8bc3fc64a7c28a5c173cac8f3da2773b8ee))

## [0.18.11] — 2026-06-02

### 🐛 Bug Fixes
- Fix(previews): migrate Job must wait for the clone DB to accept connections ([ec6680f](https://github.com/sislelabs/kuso/commit/ec6680f8f46b889cb790b1715ce85dc73075fd3a))

## [0.18.10] — 2026-06-02

### 🐛 Bug Fixes
- Fix(previews): run migrations after the seed, not at build-promote ([96e9856](https://github.com/sislelabs/kuso/commit/96e985631c06f7c22be73ac4664034114ed771b0))

## [0.18.9] — 2026-06-02

### ✨ Features
- Feat(previews): run service release hook against preview DB ([df2bd7c](https://github.com/sislelabs/kuso/commit/df2bd7cae2907a67a43a8e6af0956acbb0dac740))

### 🐛 Bug Fixes
- Fix(canvas): show only the env's DB, not both shared + per-PR clone ([d8aae62](https://github.com/sislelabs/kuso/commit/d8aae62db662ed0f9b7889f582daff183617b0b6))

## [0.18.8] — 2026-06-02

### ✨ Features
- Feat(ha): add spreadPolicy to kusoenvironments CRD schema + golden ([634087c](https://github.com/sislelabs/kuso/commit/634087cc7e73665e48e1fb2c9b9602a06b2be225))

### 🐛 Bug Fixes
- Fix(preview): repoint DB secretKeyRef envVars (READ_URL) to clone DB ([b5ae721](https://github.com/sislelabs/kuso/commit/b5ae7211e3f5d57764dcaaa2b3ffd8df101922c1))
- Fix(preview): seed job waits for Postgres readiness before dumping ([fc0658f](https://github.com/sislelabs/kuso/commit/fc0658f68033f81a234836a71e2a2f710cb08c1b))
- Fix(autoscale): guarantee a CPU request so the HPA can actually scale ([54c54e9](https://github.com/sislelabs/kuso/commit/54c54e9fe903d31b76631e693ebb00705717cec4))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.8 ship) ([d45cbc6](https://github.com/sislelabs/kuso/commit/d45cbc689dd1343c4fdff9b0288300fcf3463514))

## [0.18.7] — 2026-06-02

### ✨ Features
- Feat(ha): resolve + stamp spreadPolicy from live node count ([d1dd329](https://github.com/sislelabs/kuso/commit/d1dd329769c2df4baaf6c03c01e21f0f9e2dc494))
- Feat(ha): spreadPolicy field + chart hard/soft topology spread ([88660e0](https://github.com/sislelabs/kuso/commit/88660e05b20d483f6234b9e5d7d70483a0525163))

### 🐛 Bug Fixes
- Fix(pkg-updates): reboot path left node cordoned (post-reboot Job re-run) ([dd98641](https://github.com/sislelabs/kuso/commit/dd98641818f98d228d0f26b90641437b2d9b34b1))

### 🧪 Tests
- Test(ha): chart-render assertions for spreadPolicy ([2d591b3](https://github.com/sislelabs/kuso/commit/2d591b3775269572b3ee907184931a6a8b0b2485))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.7 ship) ([1634ce1](https://github.com/sislelabs/kuso/commit/1634ce14630e3a2172648e23a5990d1010a48adb))

## [0.18.6] — 2026-06-01

### Other
- Feat(pkg-updates) phase 3+4: apply patches + reboot orchestration ([869b685](https://github.com/sislelabs/kuso/commit/869b6850c6dcc6ba92eef536ff8b337ce7db46b9))
- Feat(pkg-updates) phase 2: advisory surface + notify ([6ac9a2e](https://github.com/sislelabs/kuso/commit/6ac9a2e08290b0332f520a5f331ef8c20c8e7837))
- Feat(pkg-updates) phase 1: host package-update probe DaemonSet ([e98187d](https://github.com/sislelabs/kuso/commit/e98187daa87254a73c374bcd49089e1f1eacd63e))

### 🐛 Bug Fixes
- Fix(backuphealth): don't @here-page when backups were never configured ([e9b1fe3](https://github.com/sislelabs/kuso/commit/e9b1fe39d25f770beda68d4c466f3f6ae4553556))
- Fix(cron): http crons crashloop with CreateContainerConfigError ([f621ece](https://github.com/sislelabs/kuso/commit/f621ece7a172ad81dfbba60d9f971d2b6de6b90e))

### 📝 Docs
- Docs(spec): host package-update advisory + patch orchestration ([1c563ac](https://github.com/sislelabs/kuso/commit/1c563ac8bb910b0ed247ea4fa9abdb97a2d10340))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.6 ship) ([dacf419](https://github.com/sislelabs/kuso/commit/dacf4192cc9dd42bd4f9e0c62847664242817cf6))

## [0.18.5] — 2026-05-30

### 🐛 Bug Fixes
- Fix(projects): card domain links to the base domain + add settings shortcut ([9b772fc](https://github.com/sislelabs/kuso/commit/9b772fc78dcf75bb606c99035343c0fbcece3ae3))
- Fix(auth): don't log out the admin when they change a group they're in ([d9d1676](https://github.com/sislelabs/kuso/commit/d9d16764e79bb4002d650dc7ef3c8efb1d83ee32))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.5 ship) ([deeffbc](https://github.com/sislelabs/kuso/commit/deeffbc265f741f5f8fc415528278637f44e41b9))

## [0.18.4] — 2026-05-30

### 🐛 Bug Fixes
- Fix(access): click-to-add multi-select popovers for members + grants ([6157e42](https://github.com/sislelabs/kuso/commit/6157e4231f0a2eab3cbd7c52d494094d25c55bc4))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.4 ship) ([1af5976](https://github.com/sislelabs/kuso/commit/1af5976d7f9b4d1254261a31529ea7c68353c24f))

## [0.18.3] — 2026-05-30

### ✨ Features
- Feat(groups): show + manage group members (roster, not blind add/remove) ([461c736](https://github.com/sislelabs/kuso/commit/461c736332bbc6271f1d75e63935e825b6069d9a))
- Feat(users): admin can set a user's instance role from the Users page ([b2ea244](https://github.com/sislelabs/kuso/commit/b2ea244530e505c199d809037d8e180b6676ea85))

### 🐛 Bug Fixes
- Fix(notifications): keep the Discord mention picker open on select ([20474d7](https://github.com/sislelabs/kuso/commit/20474d767b5633f3e938c9e2174024bb12ab7be6))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.3 ship) ([af0ca05](https://github.com/sislelabs/kuso/commit/af0ca055bb7e24c0bd96b9088ef7501bd786c65a))

## [0.18.2] — 2026-05-30

### 🐛 Bug Fixes
- Fix(notifications): persist per-event Discord mention rules server-side ([5884117](https://github.com/sislelabs/kuso/commit/5884117b7f87b8721ae3b8680a841906227481d9))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.2 ship) ([77996b1](https://github.com/sislelabs/kuso/commit/77996b19a9e818025219810468c3028e2269780d))

## [0.18.1] — 2026-05-30

### 🐛 Bug Fixes
- Fix(db): drop carried-over indexes before recreating in LogLine partition migration ([16c0b58](https://github.com/sislelabs/kuso/commit/16c0b58a71b85416dbf62d02975936ab8b40d6f1))
- Fix(notifications): persist explicit "none" Discord mention over @here default ([350c2da](https://github.com/sislelabs/kuso/commit/350c2da685fe84fb30360a464953c068ccefbd95))

### 🔨 Refactors
- Refactor: decouple served-app domain from the kuso.sislelabs.com literal ([fa89f12](https://github.com/sislelabs/kuso/commit/fa89f12ab9344a2ed2bf20510bf11ba18ff7ccc9))
- Refactor(db): purge SQLite dialect — native Postgres $N + ON CONFLICT ([d892076](https://github.com/sislelabs/kuso/commit/d89207634ec89788dda3ed8474ba0804e4a0942a))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.1 ship) ([538b1ad](https://github.com/sislelabs/kuso/commit/538b1ad19c393decc44891d79b7846138ab5a865))

## [0.18.0] — 2026-05-30

### Other
- M3: latency histograms + schema-migration gauges on /metrics ([fcd087a](https://github.com/sislelabs/kuso/commit/fcd087ac17753733bd7e1fa4fb2891c3ab13ccf3))
- M2: reconciler tests for the load-bearing untested paths ([b268882](https://github.com/sislelabs/kuso/commit/b2688829489bcedb461a9a595674c5a86d24f7cd))
- M1: versioned DB migrations (runner + first migration + ops surfacing) ([6bcf29c](https://github.com/sislelabs/kuso/commit/6bcf29c6da257eee0cd3f75d3cc0ae5effc5177b))

### 🐛 Bug Fixes
- Fix(web): project card — stack repo/domain rows + service-domain fallback + correct link ([8ddeeb4](https://github.com/sislelabs/kuso/commit/8ddeeb47fc241904df594bb1049695fa836a140d))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.0 ship) ([7507505](https://github.com/sislelabs/kuso/commit/75075058474652766042c1bbfc19c91e3e8f580c))

## [0.17.29] — 2026-05-30

### ✨ Features
- Feat(previews): clone instance-pg addons into isolated per-PR databases (tier 3) ([ef48e29](https://github.com/sislelabs/kuso/commit/ef48e294449472e2ca2f3875b965fc49f5a274c2))
- Feat(addons): record + revert addon config revisions (tier 3) ([f6b6923](https://github.com/sislelabs/kuso/commit/f6b6923416f1187aad495081ca4ff1194d18c3d9))
- Feat(services): per-service CPU/memory requests+limits (tier 3) ([57061a3](https://github.com/sislelabs/kuso/commit/57061a3646b299267e206ca8dd884c0244c4cada))
- Feat(reliability): operator blind-spot signals — poller liveness, registry GC, webhook health (tier 2) ([10aaa14](https://github.com/sislelabs/kuso/commit/10aaa1426aecd1f0666b26acfc0399a85ee552b0))
- Feat(reliability): surface control-plane backup health + addon-PVC orphan trail (tier 1) ([ad56b95](https://github.com/sislelabs/kuso/commit/ad56b9537315e187593af899b2e32f6542309762))
- Feat(github): per-service repo routing + editable default repo + card fallback ([1da9069](https://github.com/sislelabs/kuso/commit/1da90690fffe339b717dec06eb003e84adeef26b))
- Feat(web): make the project card's GitHub repo row clickable ([5dc5318](https://github.com/sislelabs/kuso/commit/5dc531851d99a28d563502747008563382bb2645))

## [0.17.28] — 2026-05-30

### ✨ Features
- Feat(builds): rollback window — keep last N images, prune older, records persist ([dddf7f8](https://github.com/sislelabs/kuso/commit/dddf7f8f6ea0124f80bcabcf7b2a1c16813c652c))
- Feat(builds): archive build summaries so deployment history survives cleanup ([1398f9c](https://github.com/sislelabs/kuso/commit/1398f9cf34f5e24e71b83bce80f6788f510ba8b9))
- Feat(web): role v2 UI — 3-role pickers, project access panel, env masking (phase 5) ([2516e6c](https://github.com/sislelabs/kuso/commit/2516e6cd34af39569caece9a0d94568e4895386b))
- Feat(authz): role v2 grant-management API (phase 4) ([fba6fba](https://github.com/sislelabs/kuso/commit/fba6fba506d07cf33abd64942eda816b2e97aab4))
- Feat(authz): role v2 data model — ProjectGrant + user roles + migration (phase 2) ([bd5ea20](https://github.com/sislelabs/kuso/commit/bd5ea20a3a82059a7dfbdfbf2bdf2121a80034b7))
- Feat(authz): role system v2 core — viewer/editor/admin (phase 1+3) ([85de7a6](https://github.com/sislelabs/kuso/commit/85de7a6c32b903352172ec01a0cff68e5064dbef))

### 🐛 Bug Fixes
- Fix(authz): instance-addon picker gate — addons:write → authenticated ([41df890](https://github.com/sislelabs/kuso/commit/41df8906b345182a521187f0322429e7c914e3e2))
- Fix(authz): close role-v2 client + stale-gate gaps from code review ([41e5e50](https://github.com/sislelabs/kuso/commit/41e5e50f42c71c5fdd76dfa164e17117a9093b1e))

## [0.17.27] — 2026-05-30

### ✨ Features
- Feat(canvas): surface per-env custom domain on node + overlay URL ([a6786c9](https://github.com/sislelabs/kuso/commit/a6786c95b42473421912b87c981ab87b9ad6ebb8))

### 🐛 Bug Fixes
- Fix(previews): seed Job DNS/db-name + cascade-delete on PR close ([7daced4](https://github.com/sislelabs/kuso/commit/7daced4f39651833469f3395738a1e3bc36a008f))

### 📝 Docs
- Docs(skill): rewrite env/secrets handling + add domains/previews; full review ([d269b3d](https://github.com/sislelabs/kuso/commit/d269b3d9ad579e5f5b504dd0e8e546ed89feb057))

## [0.17.26] — 2026-05-29

### 🐛 Bug Fixes
- Fix(projects): base-domain change now rewrites env hosts (FQN→short bug) ([3c75ab0](https://github.com/sislelabs/kuso/commit/3c75ab0877d1dab3102db6104c6d2b5f47bd7e25))

## [0.17.25] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): self-heal recreated preview env image + pin previews to 1 replica ([b48f125](https://github.com/sislelabs/kuso/commit/b48f1254c56168068b8774e4fcb3af137d74daee))

## [0.17.24] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): stop addon over-mount into preview + production envs ([12736c1](https://github.com/sislelabs/kuso/commit/12736c1e63025f180a5fc15e928bbd50b9c6c702))
- Fix(crd): add previews.baseDomain to KusoProject CRD schema ([05f4934](https://github.com/sislelabs/kuso/commit/05f49341e3be3001da5155db1e01186a1e1a8f4a))

## [0.17.23] — 2026-05-29

### ✨ Features
- Feat(previews): custom preview base domain + fix preview-DB-clone password drift ([96c681d](https://github.com/sislelabs/kuso/commit/96c681de1b4690c262786882ff89bacbb703129f))

## [0.17.22] — 2026-05-29

### ✨ Features
- Feat(env): per-env env-var overrides + fix AddEnvironment service-ref rescope ([6b2511c](https://github.com/sislelabs/kuso/commit/6b2511c61f55e08fb24b0d65c454f00e824e1e4f))

### 🐛 Bug Fixes
- Fix(rbac): grant kuso-server delete on PVCs so `project delete --purge-data` works ([491da28](https://github.com/sislelabs/kuso/commit/491da281d10c0b03ef1ecf57f9bdea9885a2ff98))

## [0.17.21] — 2026-05-29

### 🐛 Bug Fixes
- Fix(projects): use list+delete for project-scoped secret cleanup (no deletecollection RBAC) ([d849874](https://github.com/sislelabs/kuso/commit/d849874c814f908868dd018d354fb280dd1ad092))

## [0.17.20] — 2026-05-29

### 🐛 Bug Fixes
- Fix: env-unset data loss, ghcr tag pagination, updater image fallback, env-scoped domains CLI ([9681b8c](https://github.com/sislelabs/kuso/commit/9681b8c4727362807f937b9454333073399df2a5))

## [0.17.19] — 2026-05-29

### 🐛 Bug Fixes
- Fix(domains): `kuso domains add` propagates to the production env (ingress + cert) ([6feb681](https://github.com/sislelabs/kuso/commit/6feb681d42828730628c3793dfed1641d07153cf))

## [0.17.17] — 2026-05-29

### 🐛 Bug Fixes
- Fix(projects): empty subscription persists + project delete cleans orphaned secrets ([adf5106](https://github.com/sislelabs/kuso/commit/adf5106bda1597913ed4692402d606110fe6b7f4))

## [0.17.16] — 2026-05-29

### 🐛 Bug Fixes
- Fix(addons): stop perpetual helm-operator reconcile churn + gate release-hook promotion ([bedb111](https://github.com/sislelabs/kuso/commit/bedb1114efdb80b0d494aff532621b947780dc34))

## [0.17.15] — 2026-05-29

### Other
- Revert(web): drop per-env Secrets section from Variables editor ([fadcc05](https://github.com/sislelabs/kuso/commit/fadcc058c53daba09b9baa29f4f8f7fa121e472c))

## [0.17.14] — 2026-05-29

### ✨ Features
- Feat(web): per-env secrets are editable; subscribed keys count as set ([e57a932](https://github.com/sislelabs/kuso/commit/e57a932a283b58869922d9152c2958fbc97737e9))

## [0.17.13] — 2026-05-29

### ✨ Features
- Feat(web/server): show per-env secrets in Variables tab + Command propagation ([94c7524](https://github.com/sislelabs/kuso/commit/94c7524ef0eac94ae469409e97eaa91ac9704c0c))

## [0.17.12] — 2026-05-29

### 🐛 Bug Fixes
- Fix(projects): purge-data must also sweep StatefulSet-generated PVCs ([81b2986](https://github.com/sislelabs/kuso/commit/81b298651f748e345ee38c2b3440d51198e6b3e7))

## [0.17.11] — 2026-05-29

### ✨ Features
- Feat(projects): kuso project delete --purge-data ([e226f3b](https://github.com/sislelabs/kuso/commit/e226f3bd4e4cfd15e2d2a205dfbb9bbe63e7b2f9))

## [0.17.10] — 2026-05-29

### ✨ Features
- Feat(cli): kuso service set --path / --branch ([a6eeaa2](https://github.com/sislelabs/kuso/commit/a6eeaa22b021241776cf59435b65fb882c3e1835))

## [0.17.9] — 2026-05-29

### 🐛 Bug Fixes
- Fix(api): worker service creation drops FromService field ([c2b889b](https://github.com/sislelabs/kuso/commit/c2b889be4beee9b9f31bd8d2f8f95fa3cb59f879))

## [0.17.8] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): scope addons via canonical env label, not bespoke marker ([a4d05f4](https://github.com/sislelabs/kuso/commit/a4d05f447b03c61985c5a59056357e9ed46499d7))

## [0.17.7] — 2026-05-29

### ✨ Features
- Feat(cli): kuso run --follow; fix(previews): drop service-name guessing ([f1c1a58](https://github.com/sislelabs/kuso/commit/f1c1a581f703a0d766cb4c3a2a93f483b77299aa))

## [0.17.6] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): break addon-clone idempotency loop ([70fb9ad](https://github.com/sislelabs/kuso/commit/70fb9ad31fbe1c7fd21615e708def7739990c1f6))

## [0.17.5] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): default per-PR Postgres clones to ON ([42a0e3a](https://github.com/sislelabs/kuso/commit/42a0e3a71444da70e95712f61a8c2bd52e1d6cc2))

## [0.17.4] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): clone per-env secrets w/ URL rewrite + enable per-PR DB ([539bdcb](https://github.com/sislelabs/kuso/commit/539bdcbabe0e2478683af3abd9b3a0cdb3b4e643))

## [0.17.3] — 2026-05-28

### 🐛 Bug Fixes
- Fix(canvas+redeploy): env-aware build labels and branch-correct redeploy ([43c18b6](https://github.com/sislelabs/kuso/commit/43c18b6564005620fcaf60242127cb71bedff97c))

## [0.17.2] — 2026-05-28

### 🐛 Bug Fixes
- Fix(previews): default baseEnv to production in legacy mode (B1 audit) ([784226b](https://github.com/sislelabs/kuso/commit/784226b0c3bbb67e65d21b8f4791507fc1482011))

## [0.17.1] — 2026-05-28

### 🐛 Bug Fixes
- Fix(v0.17.1): secrets locking, missing-key warnings, env-var cascade tests ([2151312](https://github.com/sislelabs/kuso/commit/21513122d4d075ce7c8e0f5907c0768ce53a3ba1))
- Fix(v0.17.0 audit): subscription wiring, env-scoped refs, canvas accuracy ([6914365](https://github.com/sislelabs/kuso/commit/691436523909ae70be819ef8641c694b19a9df0f))
- Fix(rollback): env-scoped rollback (B1.1) ([edb1556](https://github.com/sislelabs/kuso/commit/edb1556fc001276fb12439ce56d9461d43d1e3b7))

## [0.17.0] — 2026-05-28

### ✨ Features
- Feat(previews): reviewer page + seed Job + PR-comment integration ([13be447](https://github.com/sislelabs/kuso/commit/13be447da2bdde055371fac3ba4923bd3ac19d4f))
- Feat(previews): trigger gating + env-var inheritance from base env ([66df21c](https://github.com/sislelabs/kuso/commit/66df21c33b5ff24e3f25b0a1282c774ce74c99f3))

### 🐛 Bug Fixes
- Fix(previews/web): hash-route reviewer page so kuso/web static-export builds ([59786f7](https://github.com/sislelabs/kuso/commit/59786f7fb42b7ea0a282409ac0f1da61f7b0f11c))

## [0.16.27] — 2026-05-28

### 🐛 Bug Fixes
- Fix(propagate): drop env's shared-secret refs when a per-env override exists ([a8ac262](https://github.com/sislelabs/kuso/commit/a8ac262c66d68ff13529db8a10fc63ec595318df))

## [0.16.26] — 2026-05-28

### 🐛 Bug Fixes
- Fix(propagate): per-env Secret overrides win over subscribed shared keys ([e1ff89c](https://github.com/sislelabs/kuso/commit/e1ff89c7ec6ab738964feea810d1e94fd2aaa240))

## [0.16.25] — 2026-05-28

### 🐛 Bug Fixes
- Fix(canvas): infer service→service edges from URL-named env keys ([4e99822](https://github.com/sislelabs/kuso/commit/4e998221a1ecd592709ecc52066b2d11c49f0c48))

## [0.16.24] — 2026-05-28

### 🐛 Bug Fixes
- Fix(subscribed-addons): respect project prefix on conn-secret allow-list ([130d50d](https://github.com/sislelabs/kuso/commit/130d50dcf5ac81191ba6eeb05f27d6e6ab86fcc8))

## [0.16.23] — 2026-05-28

### ✨ Features
- Feat: per-service addon-mount subscription (auto-migrate from legacy) ([82cde92](https://github.com/sislelabs/kuso/commit/82cde921ee51850cf3d36ecd108714450c1a4506))

## [0.16.22] — 2026-05-28

### 🐛 Bug Fixes
- Fix(propagate): drop leftover shared-secret refs when unsubscribing ([6ed8bda](https://github.com/sislelabs/kuso/commit/6ed8bda9f65ddb01b21dc1d44ca822e2b8b7d646))

## [0.16.21] — 2026-05-28

### 🐛 Bug Fixes
- Fix(ui): projects list sorted alphabetically by name ([82f7042](https://github.com/sislelabs/kuso/commit/82f7042e2df97f3210d99104747d09fb92882a03))

## [0.16.20] — 2026-05-28

### 🐛 Bug Fixes
- Fix(overlay): use env label to match env CR — staging tab no longer shows production URL ([00760e5](https://github.com/sislelabs/kuso/commit/00760e528ff4ff141998a96699d044827a1fcaf7))

## [0.16.19] — 2026-05-28

### ✨ Features
- Feat: per-env custom domains (server-side) + fix auto-host for user baseDomain ([25b54bf](https://github.com/sislelabs/kuso/commit/25b54bf5105cee01227e634acfe840e07f95e9dc))

### 🐛 Bug Fixes
- Fix(ui): NetworkingSection binds to env-scoped custom domains ([d1eb1e8](https://github.com/sislelabs/kuso/commit/d1eb1e8d2e354b607f29bd66e3abfcd0898f4e29))

## [0.16.18] — 2026-05-28

### 🐛 Bug Fixes
- Fix: always-visible canvas footer, per-env auto-domain, drift superset, eye-toggle dirty ([578a3b5](https://github.com/sislelabs/kuso/commit/578a3b5140bf5b91b671d5e4634b713f008ae335))

## [0.16.17] — 2026-05-28

### 🐛 Bug Fixes
- Fix(propagate/canvas): preserve shadow overrides; canvas prefers production env ([3767ce7](https://github.com/sislelabs/kuso/commit/3767ce797c99261d75d28a24722c7a7bbcdb6d44))

## [0.16.16] — 2026-05-28

### 🐛 Bug Fixes
- Fix(propagate): preserve per-env envVar overrides; fix overlay URL ([d4dddb7](https://github.com/sislelabs/kuso/commit/d4dddb76f2be0dcca9254d50b485662354aeb41b))
- Fix(crd): allow project-shared/instance-shared secrets in valueFrom.secretKeyRef ([1c7671a](https://github.com/sislelabs/kuso/commit/1c7671a693915875b6f50cacebebf1cfb0ae5f6d))

## [0.16.15] — 2026-05-28

### 🐛 Bug Fixes
- Fix(kube): bump default QPS/burst — propagation was rate-limited to 0 ([1ed0917](https://github.com/sislelabs/kuso/commit/1ed0917d4b0d3fdfe0bcdb16e8d4c2f6d455e0f8))

## [0.16.14] — 2026-05-28

### Other
- Debug: log env-propagation walk + per-env outcome ([2e938d4](https://github.com/sislelabs/kuso/commit/2e938d485e88698e634e0a2fc5cca0939c5e97d5))

## [0.16.13] — 2026-05-28

### 🐛 Bug Fixes
- Fix(ui): chip toggle silently no-op'd — api() double-stringified the body ([2f8363e](https://github.com/sislelabs/kuso/commit/2f8363ece124c0c44f323e06a3e6fb6c7a3fa05c))

## [0.16.12] — 2026-05-28

### 🐛 Bug Fixes
- Fix(migration): use short service name for GetService/lockService ([fe8966c](https://github.com/sislelabs/kuso/commit/fe8966c446c5936ae53c229b7f38d99b055d5ff1))

## [0.16.11] — 2026-05-28

### ✨ Features
- Feat: remove legacy mode for shared-secret subscription; auto-migrate on startup ([7b688c3](https://github.com/sislelabs/kuso/commit/7b688c36f2e73cf2a3f46b26e51bf0d55c341f4f))

## [0.16.10] — 2026-05-28

### ✨ Features
- Feat: per-service opt-in subscription for project + instance shared secrets ([2f9c84c](https://github.com/sislelabs/kuso/commit/2f9c84c0b9d7531ed1235320170f6b1a4f9a4f19))
- Feat(crd): KusoService.spec.sharedEnvKeys + Env mirror (no behavior change yet) ([a0addd5](https://github.com/sislelabs/kuso/commit/a0addd57d8556bf6e51a2545235e51bb0a28f9fa))

### 🐛 Bug Fixes
- Fix(ui): non-prod banner padding + canvas stops drawing implicit addon edges ([5245d19](https://github.com/sislelabs/kuso/commit/5245d194e99269b83b2cdda61b2f4ba2b755ac59))

## [0.16.9] — 2026-05-28

### ✨ Features
- Feat(addon): opt-in WebUI proxy + dashboard chip for mailpit/nats consoles ([d3b6938](https://github.com/sislelabs/kuso/commit/d3b6938596622636e0eaefcc560e0d8ee1a09e21))

### 🐛 Bug Fixes
- Fix(cron): use curlimages/curl for kind=http probes (was missing curl) ([7006fa6](https://github.com/sislelabs/kuso/commit/7006fa6543f807a49be93c9744b7c9240af9c4ea))

### 📝 Docs
- Docs: clarify per-env override path for build-time-inlined frontend envs ([ca8113d](https://github.com/sislelabs/kuso/commit/ca8113d226ce916a4ff25addc6ed44bf257e20b9))
- Docs: how to handle NEXT_PUBLIC_* (build-time-inlined) frontend envs ([c5eb0e9](https://github.com/sislelabs/kuso/commit/c5eb0e9e6ff44397f7f985a40b9cbd5fcf6b84cb))

## [0.16.8] — 2026-05-28

### 🐛 Bug Fixes
- Fix: prevent worker ingresses + bound rollout history ([d698e5b](https://github.com/sislelabs/kuso/commit/d698e5b737d2ede321f9d0b1514d390ff1f28574))

## [0.16.7] — 2026-05-28

### 🐛 Bug Fixes
- Fix(install): bump fs.inotify limits to avoid silent pod failures ([f6d0656](https://github.com/sislelabs/kuso/commit/f6d06568ced20e791adf7883a18521f70b48164e))

## [0.16.6] — 2026-05-27

### 🐛 Bug Fixes
- Fix(env): custom envs get own hosts; chart prunes stale tlsHosts (#5) ([932d4b9](https://github.com/sislelabs/kuso/commit/932d4b9b976c7887efd05ae422f9bc5fc8d8219c))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (from v0.16.5 ship) ([9864879](https://github.com/sislelabs/kuso/commit/9864879c3bc66269efc39f010ac8cbd11006973e))

## [0.16.5] — 2026-05-27

### 🐛 Bug Fixes
- Fix(web): project-shared addons render under every env tab (#4) ([1987363](https://github.com/sislelabs/kuso/commit/198736308de7413a47b0900416dd79af8c5e9ee6))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (from v0.16.4 ship) ([9aff33e](https://github.com/sislelabs/kuso/commit/9aff33eccafb7e566065de8573ea239544f2140a))

## [0.16.4] — 2026-05-27

### 🐛 Bug Fixes
- Fix: node-bootstrap and addon defaults — TLS pg, NATS auth, worker fromService (#3) ([c0e8dd6](https://github.com/sislelabs/kuso/commit/c0e8dd673e1b1e45d23118d8e541b223959a34c0))

## [0.16.3] — 2026-05-27

### 🐛 Bug Fixes
- Fix(crd): add 'image' to KusoService.spec.runtime enum ([1598c94](https://github.com/sislelabs/kuso/commit/1598c9422b80f56b799098602ef7294d0f6d0562))

### 📝 Docs
- Docs(skill): refresh kuso skill for v0.16.x ([333baa0](https://github.com/sislelabs/kuso/commit/333baa0fa033f7d2f85de565d6db1809821743ff))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries ([0b1a64c](https://github.com/sislelabs/kuso/commit/0b1a64cc6a63ebffe4c2039d786ff0ce756aaf8f))

## [0.16.2] — 2026-05-27

### 🐛 Bug Fixes
- Fix(env): KusoEnvironmentSpec.ReplicaCount is *int — same omitempty bug ([73da9e8](https://github.com/sislelabs/kuso/commit/73da9e84b5dda5829c245302c80250a7de16863d))

## [0.16.1] — 2026-05-27

### 🐛 Bug Fixes
- Fix(scale): KusoScaleSpec.Min is *int — omitempty was dropping min=0 ([8707ca4](https://github.com/sislelabs/kuso/commit/8707ca4e7f5fc91dfdea704598cb8ec5cc99514c))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries ([f1d65cc](https://github.com/sislelabs/kuso/commit/f1d65ccc6694f892f75d69415aabf7a22ad0c407))

## [0.16.0] — 2026-05-27

### ✨ Features
- Feat(crons): cronwatch.Watcher dispatches per-cron onFailure webhook ([f717734](https://github.com/sislelabs/kuso/commit/f7177340bb1178bb0170b83b0d440902cd287be9))
- Feat(sleep): wakeOn.excludePaths keeps callback paths warm ([b624077](https://github.com/sislelabs/kuso/commit/b6240771879a33c324985c84b66f950126c02e25))
- Feat(backups): external Postgres backup branch (PlanetScale / Neon / RDS) ([22a6e90](https://github.com/sislelabs/kuso/commit/22a6e90216d70280ea24921544194045294e0770))
- Feat(release): KusoService.spec.release.command — Heroku-style hook ([69fd2d3](https://github.com/sislelabs/kuso/commit/69fd2d3a887cfb0529398a3913b900500b0538ff))
- Feat(addons): NATS JetStream HA — 3-replica clustered StatefulSet ([cc856c2](https://github.com/sislelabs/kuso/commit/cc856c23596685b1c82f557c5ea7cf9cc6066010))
- Feat(addons): Redis + S3/MinIO scheduled backups to cluster S3 ([d404601](https://github.com/sislelabs/kuso/commit/d4046018f6d3c38b4e04816acc7863297395d58d))
- Feat(crons): KusoCron.spec.onFailure CRD field (webhook + HMAC) ([079dad2](https://github.com/sislelabs/kuso/commit/079dad24a0947a557b901e39fe763aa8a4149882))

### 📝 Docs
- Docs(sleep): warn against enabling sleep on webhook/callback services ([05bfdee](https://github.com/sislelabs/kuso/commit/05bfdee25c6b4640d61c2ab8782c50cd585eec87))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (v0.9.42-v0.9.47) ([763c1e6](https://github.com/sislelabs/kuso/commit/763c1e64a50e366d39f34318d2ecf5fea88a3269))

## [0.14.1] — 2026-05-23

### ✨ Features
- Feat(canvas): add cron / run command entries to service right-click menu ([ca6efc0](https://github.com/sislelabs/kuso/commit/ca6efc008693b2146975880c510d9effc3d1e86a))

## [0.14.0] — 2026-05-23

### ✨ Features
- Feat(env): unit C — ref-picker type-ahead + first-deploy coachmark ([4756ce1](https://github.com/sislelabs/kuso/commit/4756ce1c88b54f8edca44c43d4d63c4ed8ea9c51))
- Feat(overlay): unit B — data-driven Crons/Runs tab visibility ([6a0505a](https://github.com/sislelabs/kuso/commit/6a0505a86ea3976b3bd4cbe6c48dfada0ca803df))
- Feat(failures): unit A — server-side failure classifier + bell deep-links ([d0470e3](https://github.com/sislelabs/kuso/commit/d0470e37c07d585ed3c832f0de6e3a4dd41ef667))

### 📝 Docs
- Docs: spec for UX deep-dive top-5 fix bundle ([8739eb2](https://github.com/sislelabs/kuso/commit/8739eb2ebbc76713ae83dd3ff7e009106264147b))

## [0.13.18] — 2026-05-23

### ✨ Features
- Feat(web): surface public-TCP state on the addon Connection card ([eb573c6](https://github.com/sislelabs/kuso/commit/eb573c62e915235bd8f2a1840864b2e7033e3789))

## [0.13.17] — 2026-05-23

### ✨ Features
- Feat(web): UI toggle for the addon Public TCP endpoint ([05eaf3b](https://github.com/sislelabs/kuso/commit/05eaf3b12ec5c92509087e82ede91d6d33264bdf))

## [0.13.16] — 2026-05-23

### ✨ Features
- Feat(addons): opt-in public TCP endpoint (admin-gated) ([5bee789](https://github.com/sislelabs/kuso/commit/5bee7890505e158c5d727f60007b8727eea671ca))
- Feat: kuso db port-forward / db connect — local tunnels to addons ([fb2ee8d](https://github.com/sislelabs/kuso/commit/fb2ee8dc174d7cd26d7fbb49aa9166f78af99010))

## [0.13.14] — 2026-05-21

### 🐛 Bug Fixes
- Fix(addons): addon-add wires conn secret into existing services (closes watch-cache race) ([01876f3](https://github.com/sislelabs/kuso/commit/01876f301b12e101044c61b82fda554b32e9f206))
- Fix(addons): refreshEnvSecrets accepts explicit conn secrets ([e620f53](https://github.com/sislelabs/kuso/commit/e620f5395afb0cb16dac9f67f7697ce1843bd0c9))
- Fix(canvas): draw service→service edges for in-cluster DNS refs ([43cc05f](https://github.com/sislelabs/kuso/commit/43cc05fadbde7d1044ecc7dcdd844d38a65f8544))

### 🧹 Chores
- Chore: archive older changelog entries ([42f06f4](https://github.com/sislelabs/kuso/commit/42f06f49a3630f0bae6660c9dcda5d43af1ee148))

## [0.13.13] — 2026-05-21

### ✨ Features
- Feat(web): blast-radius warnings on service config changes ([8b0fa80](https://github.com/sislelabs/kuso/commit/8b0fa8070a097b2c0589516dd387fcb3563ae84e))
- Feat: browser terminal — interactive pod shell in the web UI ([9ce149f](https://github.com/sislelabs/kuso/commit/9ce149ffea5780e04fc8b821009904b61fe13ced))
- Feat(notify): Slack, Mattermost, Telegram, Pushover, Email channels ([9dbb513](https://github.com/sislelabs/kuso/commit/9dbb51380df87c8149c6d95465eb581f90be49bf))
- Feat(github): apply kuso.yaml on push via GitHub Contents API ([261891d](https://github.com/sislelabs/kuso/commit/261891d1ccf593f5ec4e76ba83c991fc1ce9fb76))
- Feat(crd): KusoProject.spec.configAsCode.enabled ([40ac7cf](https://github.com/sislelabs/kuso/commit/40ac7cf98550f8c82357d1eab82f78e1803706e2))
- Feat(web): config-as-code tab on the project view ([461170d](https://github.com/sislelabs/kuso/commit/461170de9ece5d3124cf5bb6200e2c209da7b8a7))
- Feat(cli): kuso apply and kuso project export ([b1f35c3](https://github.com/sislelabs/kuso/commit/b1f35c34b939c968928bb598084eab031dbc726c))
- Feat(http): GET /api/projects/{p}/spec export; wire crons into reconciler ([dc5422e](https://github.com/sislelabs/kuso/commit/dc5422e6ccceb37e6136b6bc75d85a062c4a3829))
- Feat(spec): export live project state to kuso.yaml ([a35acda](https://github.com/sislelabs/kuso/commit/a35acda357731d623ee355d6913cb36256adb6c1))
- Feat(spec): reconciler applies full field set + crons ([41fc912](https://github.com/sislelabs/kuso/commit/41fc912c58c42d5b5b4eb040f761a658d65f2a61))
- Feat(spec): cron request mapping helpers for apply ([4f7ee20](https://github.com/sislelabs/kuso/commit/4f7ee202d9894c6f2f11eaa4aa950f8073bf408c))
- Feat(spec): plan diffs crons and gates deletes behind prune ([d25329f](https://github.com/sislelabs/kuso/commit/d25329f24b665461458df07e95ab699d3879db47))
- Feat(spec): full-parity kuso.yaml schema (apiVersion, prune, crons) ([1a93e15](https://github.com/sislelabs/kuso/commit/1a93e150db8f88658e937e5e72d0c8c34ee4ffbd))

### 🐛 Bug Fixes
- Fix(builds): worker-runtime services no longer 500 on build trigger ([39dd118](https://github.com/sislelabs/kuso/commit/39dd1189dafc72bb2bba7867df67a56a1042db05))
- Fix(web): env-var diff no longer shows phantom changes for refs ([98770d4](https://github.com/sislelabs/kuso/commit/98770d45dbe7a6f8290ae782dd659626f8bfe40b))
- Fix(config-as-code): address code-review findings ([6c749ff](https://github.com/sislelabs/kuso/commit/6c749ffd7a35a88527171b48e500ba1b33672afc))
- Fix(cli): import help text references export-archive after rename ([2171378](https://github.com/sislelabs/kuso/commit/21713784abedc027c8053ce7e0ba26642edd27b2))

### 📝 Docs
- Docs: specs for TCP proxy, Postgres PITR, build vuln scanning ([ab81dc9](https://github.com/sislelabs/kuso/commit/ab81dc9fbeb302a96ecc06cbd2a035fd731972c7))

### 🔨 Refactors
- Refactor(github): parse kuso.yaml once in applyConfigFromRepo ([aa4b9b8](https://github.com/sislelabs/kuso/commit/aa4b9b8e88eff081ced7b7db56f6767e7b1c9deb))

## [0.13.12] — 2026-05-20

### ✨ Features
- Feat(kube): add ServiceSecretName and EnvSecretName helpers ([3844c62](https://github.com/sislelabs/kuso/commit/3844c62bd5c32e58469dfe8ae884738753846073))

### 🐛 Bug Fixes
- Fix(addons): keep per-service and per-env secrets in envFromSecrets fan-out ([6c71c3a](https://github.com/sislelabs/kuso/commit/6c71c3a8e4c93efbc01099038ce1e32bf0966af4))

### 🔨 Refactors
- Refactor(secrets): delegate Name to kube secret-name helpers ([3f3a158](https://github.com/sislelabs/kuso/commit/3f3a158700ec6fd1739b86367a004e3b2bc4bf26))

### 🧪 Tests
- Test(addons): assert fan-out keeps per-service and per-env secrets ([98f1422](https://github.com/sislelabs/kuso/commit/98f142252750bb9f7f53c7e28472fa512750025d))
- Test(kube): cover ServiceSecretName and EnvSecretName ([35705cc](https://github.com/sislelabs/kuso/commit/35705ccb00941ab56365aa1812316ded3ecb60a1))

### 🧹 Chores
- Chore: archive older changelog entries ([343aedb](https://github.com/sislelabs/kuso/commit/343aedb47bd3755e571952b1e8c0e29b92cfaa7b))

## [0.13.11] — 2026-05-20

### ✨ Features
- Feat(kube): add SharedSecretNames helper for envFromSecrets ([7f6958a](https://github.com/sislelabs/kuso/commit/7f6958a448dc0eba130e5d9b1c06c1ed300cf46c))

### 🐛 Bug Fixes
- Fix(addons): keep shared secrets in envFromSecrets fan-out ([d7737d5](https://github.com/sislelabs/kuso/commit/d7737d5fbff343128bcaa889af96903c554bf04e))

### 🔨 Refactors
- Refactor(github): build preview envFromSecrets via kube.SharedSecretNames ([a3b333c](https://github.com/sislelabs/kuso/commit/a3b333c413bef64f2ff7295843a8ac0ff71548d6))
- Refactor(projects): build envFromSecrets via kube.SharedSecretNames ([9b4c25d](https://github.com/sislelabs/kuso/commit/9b4c25df947c11a95ca4ded07c67e92caa164fcd))

### 🧪 Tests
- Test(addons): assert fan-out keeps shared secrets in envFromSecrets ([6a0e75e](https://github.com/sislelabs/kuso/commit/6a0e75e3c301d0de97b44e5f353c306a768fe088))
- Test(kube): cover SharedSecretNames ([8521abd](https://github.com/sislelabs/kuso/commit/8521abdb15b3d18232e7f4f4877e1ee3d3fdae85))

### 🧹 Chores
- Chore: archive older changelog entries ([3b88d83](https://github.com/sislelabs/kuso/commit/3b88d83693e0e2b2def477dec77a0c907b2689e7))

## [0.13.10] — 2026-05-20

### ✨ Features
- Feat(cli): add --private-egress flag to service set ([1842f29](https://github.com/sislelabs/kuso/commit/1842f295178fef2090a5e9920bf3d1779b499614))
- Feat(crd): add privateEgress to KusoService and KusoEnvironment schemas ([d611284](https://github.com/sislelabs/kuso/commit/d611284afa58a4cdeabc6a8083cb2d4a9cbc4aee))
- Feat(chart): stamp public-egress pod label unless privateEgress set ([e50c9a4](https://github.com/sislelabs/kuso/commit/e50c9a4e8ba7bb45140c6ecf4335206713a08787))
- Feat(services): wire PrivateEgress through PatchService and env creation ([f745593](https://github.com/sislelabs/kuso/commit/f745593e3ac4c72bd4b3562d5be678e234ba1f8f))
- Feat(propagate): mirror PrivateEgress onto env CRs ([098e6d2](https://github.com/sislelabs/kuso/commit/098e6d25f3194dcc1b3ddf6728f01f1a2295cb87))
- Feat(types): add PrivateEgress to KusoService and KusoEnvironment specs ([211a381](https://github.com/sislelabs/kuso/commit/211a38123ce00a5f42b530d630cbc8ed9179b1ec))

### 🧪 Tests
- Test(chart): cover public-egress label in kusoenvironment render ([1fa6f2d](https://github.com/sislelabs/kuso/commit/1fa6f2dea5e53ace64ba5b007d92244796e46313))
- Test(propagate): cover PrivateEgress service→env propagation ([0cd4733](https://github.com/sislelabs/kuso/commit/0cd473381b5e6950498dbc2f053f28e324add028))

### 🧹 Chores
- Chore: archive older changelog entries ([07617e3](https://github.com/sislelabs/kuso/commit/07617e301a92bc81ae8340cbfc87231b23d8af31))
- Chore: gitignore .worktrees/ ([cbaa371](https://github.com/sislelabs/kuso/commit/cbaa37112ade4bf95740e62173c3537ff13f9462))

## [0.13.9] — 2026-05-20

### 🐛 Bug Fixes
- Fix(chart): always emit POOLER_* conn keys, empty when disabled ([4cc994e](https://github.com/sislelabs/kuso/commit/4cc994e442dde4335c17aead9e994146ac0572cc))

## [0.13.8] — 2026-05-20

### 🐛 Bug Fixes
- Fix(chart): pooler must use scram-sha-256, not md5 ([8366b13](https://github.com/sislelabs/kuso/commit/8366b13b5efda9b75031b7984434d33e9a826b53))

## [0.13.7] — 2026-05-20

### ✨ Features
- Feat(web): pooler toggle in addon configuration settings ([d44f570](https://github.com/sislelabs/kuso/commit/d44f570bb0eca42d5238c3bfef6b9316b21c0441))
- Feat(web): add pooler to KusoAddonSpec and UpdateAddonBody types ([294e80a](https://github.com/sislelabs/kuso/commit/294e80ad68b011f1f97100589a8ff9f1b7228031))
- Feat(http): wire pooler field through addon create/update handlers ([79b140e](https://github.com/sislelabs/kuso/commit/79b140e8e9530fd2964417cc2246c3c2c6fadb7c))
- Feat(addons): apply spec.pooler in Add and Update ([4035e78](https://github.com/sislelabs/kuso/commit/4035e78ee05b7f4882b91276e5f5275996e4f75e))
- Feat(apiv1): add pooler field to addon create/update requests ([c0fc331](https://github.com/sislelabs/kuso/commit/c0fc33114b266183afb7ae639c94c01e8ab8b1ea))
- Feat: add KusoAddonPooler to KusoAddonSpec ([b2b718f](https://github.com/sislelabs/kuso/commit/b2b718fa930d4fd3b16130b848cdd06abaa1836c))
- Feat(chart): CNPG Pooler + POOLER_* conn keys for HA postgres addon ([270663f](https://github.com/sislelabs/kuso/commit/270663f4446c3cabc88e0f44d16a3c8d1325603d))
- Feat(chart): single-node PgBouncer template for postgres addon ([ea1d886](https://github.com/sislelabs/kuso/commit/ea1d88637345ff1447238306cbb431ddb16f731f))
- Feat(chart): add pooler.enabled default to kusoaddon values ([b1d39c9](https://github.com/sislelabs/kuso/commit/b1d39c9a686c64fcd70a7bc865c1a54fed90c7a1))
- Feat(crd): add spec.pooler.enabled to KusoAddon ([f9057c2](https://github.com/sislelabs/kuso/commit/f9057c2c9e4522d92f9c4afabcf16930b0d0abed))
- Feat(postgres): default kuso-postgres to 1 instance, HA opt-in ([a3b8fe7](https://github.com/sislelabs/kuso/commit/a3b8fe70eb724b4394601fa627f5e6a0705d3c20))

### 🐛 Bug Fixes
- Fix(chart): address pooler code-review findings ([a7cb498](https://github.com/sislelabs/kuso/commit/a7cb498e9c3dc57509e5078d86397e6ba3db17d2))

### 📝 Docs
- Docs: spec for opt-in PgBouncer on addon Postgres ([df0875a](https://github.com/sislelabs/kuso/commit/df0875ae63663a93fe25bc48e72339793c7c86ed))

### 🧪 Tests
- Test: refresh kusoaddons CRD schema golden for spec.pooler ([099b8b0](https://github.com/sislelabs/kuso/commit/099b8b0ad24c5af1e45a9f9501ee9cfff7b5bbca))

## [0.13.6] — 2026-05-18

### ✨ Features
- Feat: run log viewer, outbox health badge, per-project usage rollup ([04d1a55](https://github.com/sislelabs/kuso/commit/04d1a55a2569f90655ed543dac7d9a8914aec5f8))

### 📝 Docs
- Docs: AGENT_SMOKE_TEST.md — standardised end-to-end protocol ([edc59e7](https://github.com/sislelabs/kuso/commit/edc59e7a048d2cb675012b7854a16d74d209f6ac))

## [0.13.5] — 2026-05-18

### 🐛 Bug Fixes
- Fix(networkpolicy): allow traefik + cert-manager from their own namespaces ([8e5348d](https://github.com/sislelabs/kuso/commit/8e5348d0ea8546e8538b080185da57cabdecf45a))

## [0.13.4] — 2026-05-18

### 🐛 Bug Fixes
- Fix(networkpolicy): build pods can reach buildkit + github ([22811f0](https://github.com/sislelabs/kuso/commit/22811f0a105b82f8d10c375729f168f610d0d479))

## [0.13.3] — 2026-05-18

### 🐛 Bug Fixes
- Fix(notify): outbox SQL UPDATEs go through *Tx, not *sql.Tx ([ddbec9c](https://github.com/sislelabs/kuso/commit/ddbec9c4696edc6be7a8d99e323c56beb167ced3))

## [0.13.2] — 2026-05-18

### 🐛 Bug Fixes
- Fix(runs): live-smoke regressions before v0.13.1 went out ([bf0140b](https://github.com/sislelabs/kuso/commit/bf0140b01cbaa94685d6bee8a1a68d5d2ea09994))
- Fix(pgbouncer): make userlist world-readable so the pooler can auth ([279b4ae](https://github.com/sislelabs/kuso/commit/279b4aef1210784e1137278133ae8b0cc0a59120))

## [0.13.1] — 2026-05-18

### 🐛 Bug Fixes
- Fix: post-review P0/P1 cleanup before live ship ([67bc333](https://github.com/sislelabs/kuso/commit/67bc3332e862e87b482d5e464f607852e63e6c92))

## [0.13.0] — 2026-05-18

### Other
- Ux: settings grouping, rollback chip, deployments split, changelog cap ([2d6b8f3](https://github.com/sislelabs/kuso/commit/2d6b8f3ee1ebf152a8086665faf17338d91d4075))

### ⚡ Performance
- Perf(kube): node informer for nodewatch + nodemetrics ([67a7e15](https://github.com/sislelabs/kuso/commit/67a7e15957638e0bea396af273671a26f2a9a26b))

### ✨ Features
- Feat(runs): UI Runs tab in ServiceOverlay ([57768bd](https://github.com/sislelabs/kuso/commit/57768bd5cf76f11fb5e4525dcdc1e2cffd9289c7))
- Feat(runs): phase-write poller + MCP run tool ([359f356](https://github.com/sislelabs/kuso/commit/359f35605937c1bf523de3484334b8b4cb650a13))
- Feat(runs): KusoRun CR for one-shot task pods ([6248b7d](https://github.com/sislelabs/kuso/commit/6248b7d00bfe146eaef98e775fd6a97643f6a653))
- Feat(security): default-on NetworkPolicy for project namespaces ([6b49788](https://github.com/sislelabs/kuso/commit/6b49788a5216a3d1973d9b273aa6d35c14e412d7))
- Feat(builds): dry-run mode — compile without push or promote ([42d241c](https://github.com/sislelabs/kuso/commit/42d241cbc340483c81555c394f734bfa802f4965))
- Feat(usage): cluster cost rollup page + /api/usage ([6cbe9bb](https://github.com/sislelabs/kuso/commit/6cbe9bbc3aceb5a4fa50e74fa380893b3897f29d))
- Feat(mcp): plan verb — dry-run apply for agents ([9ceaea7](https://github.com/sislelabs/kuso/commit/9ceaea781e63537842543e057b6cc7b926a31f7f))
- Feat(db): opt-in daily partitioning for LogLine ([78f06b5](https://github.com/sislelabs/kuso/commit/78f06b5d5547245ab19e144656467f01c7ac4c40))
- Feat(notify): durable webhook delivery via NotificationOutbox ([dbcbddd](https://github.com/sislelabs/kuso/commit/dbcbddd83fb78fd3082c1890334bc8b0c82ba39c))
- Feat(deploy): PgBouncer transaction pooler in front of CNPG ([f17d241](https://github.com/sislelabs/kuso/commit/f17d241ff2b479d3ef1e414e0652b3c6e18e8300))
- Feat(instancepg): periodic health probe surfaces unhealthy phase ([bd7d944](https://github.com/sislelabs/kuso/commit/bd7d94425bfa0884e989ebf0b97cd9f7ed9a07f4))

### 🐛 Bug Fixes
- Fix(ui): visibility toggle knob no longer overruns the label ([1f8d206](https://github.com/sislelabs/kuso/commit/1f8d206e8b9f2af140622a6f1faced6240470694))
- Fix(sec): scope kuso-server secrets per-ns + instancepg ssl + leader gate ([358105b](https://github.com/sislelabs/kuso/commit/358105b538b849c4f242e9e37c3df9b5a1626158))

### 📝 Docs
- Docs(work-plan): mark Phase 6 status + per-feature deferrals ([4a4f8ce](https://github.com/sislelabs/kuso/commit/4a4f8ce0fb476ad9196ff194e31c4a3e24ec45ec))

### 🔨 Refactors
- Refactor: split builds.go + projects.Service interface seam ([4d56ded](https://github.com/sislelabs/kuso/commit/4d56ded7df646afb66061b9874cc1e55046ff44a))

### 🧹 Chores
- Chore(previewdb): document instance-pg clone gap ([f47b182](https://github.com/sislelabs/kuso/commit/f47b1820104e871215f130ff758bcd9090249d68))
- Chore(docs): drop internal review + planning docs ([1f14b91](https://github.com/sislelabs/kuso/commit/1f14b914313177fe78f60e6f82e21803fe7dab1d))

## [0.12.1] — 2026-05-18

### ✨ Features
- Feat(cli): kuso instance-pg subcommands; fix: NotFound is not an error ([9a2d95a](https://github.com/sislelabs/kuso/commit/9a2d95a8ac3726bb04725ffe4cb64ce032e19563))

## [0.12.0] — 2026-05-18

### ✨ Features
- Feat(ui): /settings/database — first-class cluster Postgres page ([bebb97f](https://github.com/sislelabs/kuso/commit/bebb97fcece40f7ba592e4ec474914f1490ee3f5))
- Feat(instance-pg): cluster-shared Postgres as a first-class service ([df70935](https://github.com/sislelabs/kuso/commit/df70935ba3d3412a16f850ba5251158362b5a839))

## [0.11.6] — 2026-05-16

### 🐛 Bug Fixes
- Fix(notify, ui): synthetic-ref + Site link + bell-feed clear ([acab56c](https://github.com/sislelabs/kuso/commit/acab56c8c775e4146da667c99d5e07418e0ee099))
- Fix(secrets): detect shadow conflicts at write time ([4ec8c27](https://github.com/sislelabs/kuso/commit/4ec8c2786758951ee7a6f39c798c793286227251))
- Fix(release.sh): auto-recover from tag wedge + publish GH release ([c1525d8](https://github.com/sislelabs/kuso/commit/c1525d849bc2b321554fd8a2b59cdeeb3f24406b))

## [0.11.5] — 2026-05-16

### 🐛 Bug Fixes
- Fix(projects): card click reliably nav into kuso ([778032a](https://github.com/sislelabs/kuso/commit/778032a91d6dc521d2dff23f701fd0ed95609f73))

## [0.11.4] — 2026-05-15

### ✨ Features
- Feat(notify): rich Discord cards across build/pod/node events ([5b268a8](https://github.com/sislelabs/kuso/commit/5b268a8852055c5be3c4f50340dcdcd53881b390))

### 🐛 Bug Fixes
- Fix(logs): coalesce continuation lines so multi-line tracebacks stay readable ([c3b1c4e](https://github.com/sislelabs/kuso/commit/c3b1c4ed5cf7bccc2159bb86bc6b86bb9e82d8dd))
- Fix(shared-secret): roll dependent envs on set/unset, surface count in CLI ([5f7d350](https://github.com/sislelabs/kuso/commit/5f7d350fb599f51151b934df342e8daafd4aad44))
- Fix(varrefs): ${{ svc.URL }} resolves to the actual kube Service name ([f14e486](https://github.com/sislelabs/kuso/commit/f14e486fa84a5c00d5d55e4324331f544070a32a))

## [0.11.3] — 2026-05-15

### ✨ Features
- Feat(projects): per-card CPU/RAM rollup + rewired card links ([571e814](https://github.com/sislelabs/kuso/commit/571e81450c05870f7925ebf3b59b18c035178fdd))

### 🐛 Bug Fixes
- Fix(notify): absolutify embed URLs so Discord stops 400ing ([8a0bdb0](https://github.com/sislelabs/kuso/commit/8a0bdb04988fc02cae5ab86ea25bcafe1137fdea))
- Fix(release.sh): use ghcr token-dance in visibility precheck ([e761a8a](https://github.com/sislelabs/kuso/commit/e761a8a05c72dbc658ea94bb5b88e0412c4f9472))

## [0.11.2] — 2026-05-15

### 🐛 Bug Fixes
- Fix(crd): reconcile spec.* drift between Go structs and CRD yamls ([3604a93](https://github.com/sislelabs/kuso/commit/3604a937ea91c830970309a413cb5366906d7c0d))
- Fix(rbac): grant kuso-server access to kusoes CRD ([ca57586](https://github.com/sislelabs/kuso/commit/ca57586e8e2fa2018733e7c4515d6fdee4ed1e32))
- Fix(rbac): grant kuso-server configmaps:patch/delete + crd:get/create/update/patch ([47ef4ad](https://github.com/sislelabs/kuso/commit/47ef4ad52368c8947b9169054d2e739bc110d3a4))
- Fix(release.sh): fail loudly when a release's images aren't public on ghcr ([c2936af](https://github.com/sislelabs/kuso/commit/c2936afbedf62b2aa864ee8e7263faf77f54e59c))

## [0.11.1] — 2026-05-15

### 🐛 Bug Fixes
- Fix: propagate Runtime service→env; draw auto-injected addon edges on canvas ([79ab047](https://github.com/sislelabs/kuso/commit/79ab04797a0ea47ba81261bed5d8d171410fd316))
- Fix(release.sh): real breaking-change detection + hard-fail on tag-push collision ([9deac15](https://github.com/sislelabs/kuso/commit/9deac1541d489f2e371ceec08be9780352081cf0))

## [0.11.0] — 2026-05-15

### Other
- Fix+test(crons): reject Quartz ? + @-macros that kube CronJob can't parse (P1-6) ([564a9ca](https://github.com/sislelabs/kuso/commit/564a9ca9f175f3a40a4433e15ba92d460bb96897))
- Ux(welcome): two real paths forward on non-admin GitHub-blocked state (UX P0-A) ([df9980c](https://github.com/sislelabs/kuso/commit/df9980c269f9d6205ed2b7b92610b2778510b60c))
- Ux(services/new): deploy-from-image source mode (UX P0-B) ([2a90173](https://github.com/sislelabs/kuso/commit/2a901736dd348f59b424c948902b3a5205ae0619))
- Ux(deployments): surface build failure cause inline + banner (UX P0-C) ([73131d5](https://github.com/sislelabs/kuso/commit/73131d55e22ae329677e914ce8c8ce5e87cc2e33))

### ✨ Features
- Feat(cli): surface build error message in `kuso build list` ([18aeb0b](https://github.com/sislelabs/kuso/commit/18aeb0bc4f90c95df90de8ad0bc901f174afd44a))

### 🐛 Bug Fixes
- Fix(crd): add spec.internal to kusoservices schema ([be3ab76](https://github.com/sislelabs/kuso/commit/be3ab7650149e79c56beb6ec6e9e937d10d4af9d))
- Fix(sec): drop pods/portforward from kuso-server RBAC + document the split (Sec F-07 partial) ([9771c91](https://github.com/sislelabs/kuso/commit/9771c9137bcfc593b47ab8ac47e164057e0cb029))
- Fix(sec): validate static/buildpacks/image refs against shell injection (Sec F-03) ([1eddce3](https://github.com/sislelabs/kuso/commit/1eddce3dfe3a0eff725c11b92d4b2919420c8572))
- Fix(buildcontroller): stamp app.kubernetes.io/instance on build pods ([a049f0f](https://github.com/sislelabs/kuso/commit/a049f0ff644dd1249bcc4cc3dbc33ad8a77d56cb))
- Fix(sec): buildcontroller refuses unmanaged-namespace KusoBuild CRs (Sec F-02) ([1d2d9fc](https://github.com/sislelabs/kuso/commit/1d2d9fcfe1c323b18437ac2aa9d5282d418a7d29))
- Fix(buildcontroller,buildreaper): single-shot handler registration (Correct P0-3) ([ad5b27a](https://github.com/sislelabs/kuso/commit/ad5b27aea1bf30b8f221bab8c41b33a2759e337d))
- Fix(kube): RMW retry on env/addon/cron updates closes lost-write on 409 (Correct P0-2) ([0da0655](https://github.com/sislelabs/kuso/commit/0da0655119447753c328d16008f14ff09bd498a3))
- Fix(install): restore managed-by label on the home namespace ([a15a6a2](https://github.com/sislelabs/kuso/commit/a15a6a212b4837b12a8e420d74a949b591cfdb36))
- Fix(rbac): grant kuso-server serviceaccounts:create for in-process buildcontroller ([7708ae8](https://github.com/sislelabs/kuso/commit/7708ae8523252b24f132db4b8291a5fd2f95a8ce))
- Fix(install): chmod 0444 on admin password file so non-root kuso user can read ([6cd8529](https://github.com/sislelabs/kuso/commit/6cd852936c0305781ebfc9d3d2c1c9f3aa128ce3))

### 📝 Docs
- Docs: pass-4 review reports (post-v0.10.0) ([ade1bf9](https://github.com/sislelabs/kuso/commit/ade1bf91b0b8e638bf7cd8b445efbc677b039d97))

### 🔨 Refactors
- Refactor: drop more back-compat paths (HMAC auth, prisma-int64, env aliases) ([cd0309d](https://github.com/sislelabs/kuso/commit/cd0309d8d8868dbc7b177d8838cdc0156c41ee89))
- Refactor: drop back-compat paths obsoleted by v0.10 + single-tenant policy ([5861bfc](https://github.com/sislelabs/kuso/commit/5861bfc4589b789060d1032e1da45315d3a53efd))
- Refactor(db): introduce per-domain views over *DB (Arch P0-2 wedge) ([554a662](https://github.com/sislelabs/kuso/commit/554a662d1bc9905ac6ff0d3b435aadd683b560a8))
- Refactor(projects): extract service→env propagation to propagate.go (P0-1 partial) ([167a931](https://github.com/sislelabs/kuso/commit/167a931ed43937a8cebbf7804932f0f9f5267bd2))
- Refactor(kube): owner-ref env + cron CRs to parent service (Arch P1-2) ([4838188](https://github.com/sislelabs/kuso/commit/483818871313f61987b1b608b1126386036912d0))
- Refactor(kube): route list-by-labels through informer cache (Arch P1-1) ([5dfc7c1](https://github.com/sislelabs/kuso/commit/5dfc7c17ce7f0afea18a14c8648257b2ce61003d))
- Refactor(builds): extract pure helpers to refs.go (Arch P0-3 partial) ([7413502](https://github.com/sislelabs/kuso/commit/7413502ddd39cff50ed978e545d59e337c1099f8))

### 🧪 Tests
- Test(buildcontroller): leader gate + running-map dedup + instance-label pin (P1) ([aef4b95](https://github.com/sislelabs/kuso/commit/aef4b953714e3a53bda5253cb11d403aba9737cb))
- Test(migration): cover import paths + extract interfaces (P1-5/P1-12) ([6372a50](https://github.com/sislelabs/kuso/commit/6372a50803f75fa4d91baf5361b8ba7b4c33ff3b))

## [0.10.0] — 2026-05-13

### Other
- Build(server): lay out workspace modules in Docker build context ([8126912](https://github.com/sislelabs/kuso/commit/81269120f7523ff44337bb51f51c97f8dec02894))
- Build(server): bump go builder image to 1.26 (matches go.mod requirement) ([95d2554](https://github.com/sislelabs/kuso/commit/95d2554bd2936c36cc1b86700848d102bd09390a))
- Ux(addon): dirty tracking + unified SaveBar in AddonOverlay (UX P0) ([acdb593](https://github.com/sislelabs/kuso/commit/acdb593cc9e1ed3d3d6d6a3541e0f56fa3a29067))
- Ux(project): honour ?tab= query param when opening overlay (UX P0) ([4f331c0](https://github.com/sislelabs/kuso/commit/4f331c0cfe1d7c54c06215b429493e383c2c6171))
- Ux(P2 polish): SaveBar swallows promise rejections, /welcome handles non-admin GH (P2 batch) ([e75d8b2](https://github.com/sislelabs/kuso/commit/e75d8b2c148664cac0d929d31d49b5532a4f417d))
- Ux(overlay): scroll active tab into view on change, not every render (U-P1-I) ([acefcae](https://github.com/sislelabs/kuso/commit/acefcae24cbf306aa691f34964a3da43726a8861))
- Ux(overlay): surface saveError inline on the unified SaveBar (U-P1-H) ([68c0c35](https://github.com/sislelabs/kuso/commit/68c0c350d65e50f6f503d4af76a84d48971be0ba))
- Ux(service-logs): replace 'live tail' with honest 10s-poll copy (U-P1-G) ([da74fb2](https://github.com/sislelabs/kuso/commit/da74fb28c69ec75050a88f6b2e61bdcbc920c050))
- Ux(projects/new): wire restoreFormDraft for post-login restore (U-P1-F) ([e438880](https://github.com/sislelabs/kuso/commit/e438880c8d265582605b824893186f8f3bdccaca))
- Ux(logs): add scroll-pause indicator + jump-to-live affordance (U-P1-E) ([3e3f86c](https://github.com/sislelabs/kuso/commit/3e3f86c0e0caacd2bd0ac346ac8c1de0a66655b9))
- Ux(welcome): rescue Step 2 dead end with explicit CTAs (U-P1-D) ([8d5ca65](https://github.com/sislelabs/kuso/commit/8d5ca65c0f36f9dad4cba0e67648d398851087db))
- A11y(projects): add health aria-label to project-card live counter (U-P1-C) ([dfc9f32](https://github.com/sislelabs/kuso/commit/dfc9f32fe3fb59f9678ce2681c36cf8d944e3a06))
- Ux(settings): show Activity tile for audit:read, not settings:admin (U-P1-B) ([64b77ec](https://github.com/sislelabs/kuso/commit/64b77ec3860372210fb2b2b262a3309e5025b302))
- Ux(variables): wire EnvVarsEditor save/discard into overlay SaveBar (U-P0-D) ([28ed0d5](https://github.com/sislelabs/kuso/commit/28ed0d5e36dd691b4db73c5b228430224daebd87))
- Ux(projects): break /welcome redirect loop via sessionStorage memo (U-P0-C) ([d4e5f77](https://github.com/sislelabs/kuso/commit/d4e5f77b67e6b15f40e91c14058c0a595d7b17e8))
- Ux(welcome): add Step 3 deploy CTA, stop dumping users on empty canvas (U-P0-A) ([5dd2724](https://github.com/sislelabs/kuso/commit/5dd2724a279e06601c5d01c91812efdc417eb10b))

### ✨ Features
- Feat(buildcontroller): render KusoBuild → Job in-process, retire helm path (D-01) ([40d61e0](https://github.com/sislelabs/kuso/commit/40d61e0907ead886b89c3ef5ce4e71a3dd992f5d))
- Feat(buildreaper): watch KusoBuild done-transitions, reap helm secrets (D-01 partial) ([12a38b4](https://github.com/sislelabs/kuso/commit/12a38b43661b7471af111c4f0bb1bbcee950cc33))
- Feat(coolify-import): build commit endpoint + wizard commit step (U-P0-B) ([9dab547](https://github.com/sislelabs/kuso/commit/9dab547c9444b121cb1727d6d35b0e6fee41bccc))
- Feat(web): guided onboarding wizard at /welcome (U-P0-2) ([f723803](https://github.com/sislelabs/kuso/commit/f72380394882ebaf95b3623d0eaef2f666537dc0))
- Feat(import): Coolify import preview endpoint + wizard skeleton (U-P0-1) ([8cda6d7](https://github.com/sislelabs/kuso/commit/8cda6d736ecbdf7e2d65f7fc19cd03e7d64842ea))
- Feat(web): audit log UI under /settings/activity (U-P0-3) ([6dd421b](https://github.com/sislelabs/kuso/commit/6dd421b8bb1fd9a3344f2325b4f5cffe00e2f55e))

### 🐛 Bug Fixes
- Fix(coolify-import): conditional https:// prefix on GitRepository (Correct F-17) ([93d963e](https://github.com/sislelabs/kuso/commit/93d963e689da39a672502c7622c9d500d6537595))
- Fix(projects): delta-ops retry on helm-operator conflict (Correct F-03) ([25004fa](https://github.com/sislelabs/kuso/commit/25004faf563e126b04c9a02605ce44e385328d7e))
- Fix(notify): wrap INSERT+cap-prune in one transaction (Correct F-01) ([13018d2](https://github.com/sislelabs/kuso/commit/13018d20f1246b7e948f8c4c89dde11a3de60722))
- Fix(sec): NetworkPolicy gates BuildKit on kuso-managed namespace label (Sec P0-3) ([56f28b0](https://github.com/sislelabs/kuso/commit/56f28b03988e13c15e253e5e607ec116df07b619))
- Fix(sec): honour X-Forwarded-* in invite URL only from trusted proxies (Sec P1-2) ([497c338](https://github.com/sislelabs/kuso/commit/497c338e4bcfad221ff1fc89b1f733648aff564e))
- Fix(sec): validate repo.path against shell-injection (Sec P1-1) ([d834926](https://github.com/sislelabs/kuso/commit/d8349266037c8741c04f0f08e8eba86f0e97c7b8))
- Fix(sec): default KUSO_REQUIRE_SIGNATURES=true in install.sh (Sec P0-2) ([5e14a99](https://github.com/sislelabs/kuso/commit/5e14a99398d6cc9ac38783ae986ee79890ef35dc))
- Fix(sec): gate POST /api/system/update on system:update perm (Sec P0-1) ([10b91bf](https://github.com/sislelabs/kuso/commit/10b91bf2c16e5cb36d003829e93921276c01258c))
- Fix(server): schema-drift surfaces via readyz, refuses writes (A-P0-3) ([756b5cf](https://github.com/sislelabs/kuso/commit/756b5cf933101237b0bd2d31f313f770b52aa098))
- Fix(security): generic Coolify error response (S-P2-1) ([5f3de42](https://github.com/sislelabs/kuso/commit/5f3de42c4903677f6f111531740dd26e1ed4eab6))
- Fix(security): label-selector concat sites → kube.LabelSelector (S-P1-3) ([433954c](https://github.com/sislelabs/kuso/commit/433954c7edc46b88a783d8c6ac783fdd20598a5d))
- Fix(updater): honour requireSignatures on ErrUnsignedNoKey (S-P1-1) ([21fd148](https://github.com/sislelabs/kuso/commit/21fd148a30e1d90ad2867b48fad306412afe658b))
- Fix(security): SSRF guard on Coolify importer + shared httpx (S-P1-2) ([a928077](https://github.com/sislelabs/kuso/commit/a92807780dfb9b0a2e2bb452b1995d213cc3f736))
- Fix(db): cap project IN-clause length in ListNotificationEventsForProjects (B8) ([61e576c](https://github.com/sislelabs/kuso/commit/61e576c984f913147eed804b0077edc3b8d66cbc))
- Fix(handlers): pass ResponseWriter to MaxBytesReader (B7 from followup) ([30b9433](https://github.com/sislelabs/kuso/commit/30b94334533eff04e01a029622655c7a14f75e0b))
- Fix(coolify): plumb ctx through client + cap response body (B4, B5) ([4504aac](https://github.com/sislelabs/kuso/commit/4504aacc0cab683ae4933e734978178b50ca3509))
- Fix(projects): hoist KusoProject fetch out of per-env loop (B3 from followup) ([63f05bd](https://github.com/sislelabs/kuso/commit/63f05bdc84faa4697b2ab678dec610815c375f9d))
- Fix(projects): hold per-service mutex in SetEnvWithOpts (B2 from followup) ([ceb252f](https://github.com/sislelabs/kuso/commit/ceb252fb46566241e57ed9b8efecfcbb84ab1892))
- Fix(backup): defer cancel() in cleanup path (B1 from followup review) ([f80ee92](https://github.com/sislelabs/kuso/commit/f80ee92271b9acde638e7f5262a9bcc10d4e17cb))
- Fix(build): bake env-detect image with rg+jq preinstalled (S-P2-3) ([3636e78](https://github.com/sislelabs/kuso/commit/3636e780f067b6d8b012cbfd70dccdab139cc372))
- Fix(projects): single chokepoint for service→env propagation (A-P0-3) ([e78c7f2](https://github.com/sislelabs/kuso/commit/e78c7f26c9cbdfa5e3ea05a7e25547a0997bc1fc))
- Fix(web): unified overlay SaveBar via useOverlayDirty (U-P1-1) ([000de18](https://github.com/sislelabs/kuso/commit/000de18c00893fd2d35b69f27e993dfde3abcfa6))
- Fix(web): CommandPalette indexes env vars + service actions (U-P2-8) ([e43c4b7](https://github.com/sislelabs/kuso/commit/e43c4b76177ef9ed57426de4c7556f53ad7f74d4))
- Fix(web): EnvironmentSwitcher to Popover+Command primitive (U-P2-1) ([cf40661](https://github.com/sislelabs/kuso/commit/cf406619e65c337d0bf480633be97eacbc00599d))
- Fix(web): kebab affordance on canvas nodes (U-P2-7) ([fb57dc1](https://github.com/sislelabs/kuso/commit/fb57dc1ab73bbe68ce88507ed61c868cb7c8bd31))
- Fix(web): scope mobile interstitial to settings pages (U-P2-3) ([12fdc19](https://github.com/sislelabs/kuso/commit/12fdc1918bde25e95aa87820be8aabff9f3501e6))
- Fix(web): split overlay drift chip into state pill + diagnostic (U-P2-9) ([abdff44](https://github.com/sislelabs/kuso/commit/abdff44448cb7d356613a0484c38fa10a3b746b5))
- Fix(web): explain "fresh addons" inline on non-prod banner (U-P2-2) ([ca655bd](https://github.com/sislelabs/kuso/commit/ca655bd92e6e00ce0dd4a346f8ed408550129444))
- Fix(web): pin Settings tab on service overlay (U-P1-2) ([9afb982](https://github.com/sislelabs/kuso/commit/9afb982e8427afe94b762f0d9a70f890ad77bc6e))
- Fix(notify): non-admin notifications bell with project-scoped feed (U-P1-4) ([cc1c3f0](https://github.com/sislelabs/kuso/commit/cc1c3f0b460a21de8364c25b8502edccf65129d4))
- Fix(web): locked settings cards explain how to unlock (U-P1-7) ([59197f5](https://github.com/sislelabs/kuso/commit/59197f5ed109a2d950e6aa2621a79218a7a04a03))
- Fix(web): per-project Settings cog in TopNav (U-P1-8) ([e623a2b](https://github.com/sislelabs/kuso/commit/e623a2b461c5118c14ada1d578b7f2c0abf8b43b))
- Fix(web): hover-revealed service URL on project cards (U-P1-10) ([e962a3f](https://github.com/sislelabs/kuso/commit/e962a3f1d8b071cfc0e0202d8c14117781103ec5))
- Fix(web): partial-down + zero-live colors on project cards (U-P1-5) ([4920356](https://github.com/sislelabs/kuso/commit/492035687395342a2d74f314e963bb50ea936f1b))
- Fix(web): Add addon CTA on empty project (U-P1-3) ([d23c08c](https://github.com/sislelabs/kuso/commit/d23c08c9d2e22b67f1b732ccae04879317c8def7))
- Fix(web): surface previews toggle on /projects/new (U-P1-6) ([51ddccc](https://github.com/sislelabs/kuso/commit/51ddcccde5211ef6793ba5bbb4fcf51540994757))
- Fix(web): description field on /projects/new (U-P2-4) ([3617517](https://github.com/sislelabs/kuso/commit/3617517d9bf5221f73e2753717a5b01a0b498c90))
- Fix(web): replace <service> placeholder in /projects/new URL preview (U-P2-5) ([a54a33a](https://github.com/sislelabs/kuso/commit/a54a33adebfdc595548b113daed5ceba29c5b408))
- Fix(web): gate Updates settings card on SettingsAdmin (U-P2-6) ([fd31248](https://github.com/sislelabs/kuso/commit/fd3124835eff465a09ae873848ce202d8593a5ac))
- Fix(review): release signing, persistent rate limit, schema check + 5 more ([94f637e](https://github.com/sislelabs/kuso/commit/94f637e585781d66bdea6d3429fa7100c7628a6a))
- Fix(review): architecture extracts + 8 more P1/P2 findings ([c579c33](https://github.com/sislelabs/kuso/commit/c579c33e9ed13cd84fecf54858e07971e6396a14))
- Fix(review): land P0 review findings + 6 P1/P2 fixes ([5f229e3](https://github.com/sislelabs/kuso/commit/5f229e36d480e44306bd9579b1123e99e0a31506))
- Fix(addon-sql): stop wide tables from blowing out the overlay ([26cc871](https://github.com/sislelabs/kuso/commit/26cc871a084fd91aea868e885baa2f363ccf215c))

### 📝 Docs
- Docs(auth): correct misleading fail-open comment on RevocationChecker (Sec P1-4) ([dd5c9a3](https://github.com/sislelabs/kuso/commit/dd5c9a3fa6e2f3959fd53aef706675027085108e))
- Docs: pass-3 review reports ([8ff705d](https://github.com/sislelabs/kuso/commit/8ff705de07ac7e50275e926e4e5f077e5ae2ce37))
- Docs: schema-migration recipe + release.sh nudge (A-P1-5) ([40b3a0f](https://github.com/sislelabs/kuso/commit/40b3a0f697475c0ff83aa2abbcef5e4810a0fe3a))
- Docs: P2 security polish — env-detect tag note + ListInstallations scope (P2 batch) ([b1acbff](https://github.com/sislelabs/kuso/commit/b1acbff3b5bfc9225656ac8ccce1fb7dc14cbce8))

### 🔨 Refactors
- Refactor(api): fill out apiv1 with service + addon + env DTOs (A-01) ([684a316](https://github.com/sislelabs/kuso/commit/684a316dd044b773cf97864d9f5b771d4bc34974))
- Refactor(import): extract internal/migration service from handler (B-01) ([f96c5ef](https://github.com/sislelabs/kuso/commit/f96c5ef5293a5005190c57cc4bb8fce04120a23b))
- Refactor(coolify): promote mapping helpers to shared module (A-04) ([92b805c](https://github.com/sislelabs/kuso/commit/92b805c6bc8a207d340a774346ea7ec1c5bb1d3a))
- Refactor(architecture P2): rename nodes→nodeshape, sweep stale propagator refs (P2 batch) ([0ecb469](https://github.com/sislelabs/kuso/commit/0ecb469d80ac78c519b45545e6af626e0227cdad))
- Refactor(server): handlers decode POST/PATCH projects via apiv1 (A-P1-4) ([bb01897](https://github.com/sislelabs/kuso/commit/bb01897a627cf0c199713172a64217ed2279ccd2))
- Refactor(coolify): extract to shared workspace module (A-P0-1 from followup) ([19479d5](https://github.com/sislelabs/kuso/commit/19479d5eefb19c27dd3f01f802fde11d94a94674))
- Refactor(projects): delete unused facades.go (A-P1-3 from followup) ([d1cdf8c](https://github.com/sislelabs/kuso/commit/d1cdf8ca442885490a20fa4074939211f79cd853))
- Refactor(projects): delete invalidateDescribe shim (A-P1-2 from followup) ([60e3d40](https://github.com/sislelabs/kuso/commit/60e3d40a176d50a5cfa40e532cdcb0c11b267e86))
- Refactor(projects): delete dead per-field propagators (B6 from followup) ([8b454df](https://github.com/sislelabs/kuso/commit/8b454dfc4cece4b46d9633885cc54c46373a0528))
- Refactor(projects): introduce ProjectAPI / ServiceAPI / EnvironmentAPI facades (A-P1-1) ([fd073e3](https://github.com/sislelabs/kuso/commit/fd073e36e98aeba5a13d218670add4ea93e95b81))
- Refactor(api): extract shared apiv1 DTO module (A-P1-3) ([9f42bd7](https://github.com/sislelabs/kuso/commit/9f42bd70d6490d56336daaeb7ff9bcc9f4364486))
- Refactor(http): extract mountAuthenticatedRoutes out of NewRouter (A-P1-2) ([b8057d9](https://github.com/sislelabs/kuso/commit/b8057d9586c450323f286a1a7458f50a1f115b95))
- Refactor(web): move shared-secrets API calls into features/ (A-P1-8) ([42d1b22](https://github.com/sislelabs/kuso/commit/42d1b223d5f8fed925871b71eae3e9e9b7d52f32))

## [0.9.79] — 2026-05-11

### Other
- Ux(service-settings): drop "test access" button + style Internal-only as toggle ([ce37a1d](https://github.com/sislelabs/kuso/commit/ce37a1d42ee619129744895cca7f60aa7ce10c39))

## [0.9.78] — 2026-05-11

### ✨ Features
- Feat: security hardening + project export/import + CLI parity ([b3f5f73](https://github.com/sislelabs/kuso/commit/b3f5f738cb36af74810ff7de84e0130fc7991138))

### 🐛 Bug Fixes
- Fix(updater): graceful default for unsigned-no-key state ([d852342](https://github.com/sislelabs/kuso/commit/d8523420fa3f7590d3dfa58bc697c55cfe7266f2))

## [0.9.77] — 2026-05-11

### Other
- Ux: trim user dropdown + alpha-sort env vars ([0e3c90b](https://github.com/sislelabs/kuso/commit/0e3c90b0ddc9f2a800315f6424b40675e0338132))

## [0.9.76] — 2026-05-11

### Other
- Ux(settings): tighter Source + Build rows ([0487477](https://github.com/sislelabs/kuso/commit/0487477ab158837c32bec9d73a3c7c7e43093f3f))

## [0.9.75] — 2026-05-11

### ✨ Features
- Feat(github): one-click "Sign in with GitHub" provisioning for services ([65c11a7](https://github.com/sislelabs/kuso/commit/65c11a7d4c7b6263a6bd3a6c9b427e20f9e3ba0c))

### 🐛 Bug Fixes
- Fix(builds): poll every 5s, not 30s — BuildKit warm-cache builds completed in <30s so the poller's first tick saw 'succeeded' without ever observing 'running'. UI showed PENDING all the way through despite logs streaming. ([723a600](https://github.com/sislelabs/kuso/commit/723a600ea8c9e69407ec23dfe1bcd06abaaa838d))

## [0.9.74] — 2026-05-11

### Other
- Ux(canvas): pulse on pending/queued builds too, not just running ([e4943c6](https://github.com/sislelabs/kuso/commit/e4943c65599b84261f1e56b4ab686d6e92f217b7))

## [0.9.73] — 2026-05-11

### Other
- Build: long-lived shared BuildKit daemon — Coolify-style architecture ([062f6ae](https://github.com/sislelabs/kuso/commit/062f6ae006bacd68f6eedd350e31a8518bb737b0))
- Build: swap kaniko for moby/buildkit:rootless ([5b02d5a](https://github.com/sislelabs/kuso/commit/5b02d5a04f83c5ce20b4884328e794237aa6bcd8))

### 🐛 Bug Fixes
- Fix(kusobuild): buildkit cache ref must be tag-based (repo:buildcache) — kaniko used a /<repo>/.cache path suffix which buildkit's registry exporter rejects as 'invalid reference format' ([7554014](https://github.com/sislelabs/kuso/commit/7554014ffae9492dde3966701b37918f17761763))
- Fix(kusobuild): hardcode buildkitd host — values.yaml didn't define .buildkitd subtree and helm fails on nil-pointer access in templates. The service name is invariant across kuso installs anyway. ([33dd5af](https://github.com/sislelabs/kuso/commit/33dd5afcc769a36d36064ed4540893a0acd36ae8))
- Fix(buildkitd): readiness probe must use --addr tcp:// — buildctl defaults to unix socket which doesn't exist when daemon is TCP-only ([c999c77](https://github.com/sislelabs/kuso/commit/c999c7735cdae3099b90c9d96fc1df0dd25bf02a))
- Fix(kusobuild/buildkit): allowPrivilegeEscalation=true + SETFCAP/SETPCAP — rootlesskit's newuidmap is setuid, needs both to install the inner-userns UID map. Without these buildkitd never starts ('newuidmap: Could not set caps'). ([bada7c8](https://github.com/sislelabs/kuso/commit/bada7c82141cd6e58fb65d9c6791d22b147127ed))
- Fix(kusoenvironment): drop pod-level runAsNonRoot — rejects any image with a named USER (nextjs, node, nginx, etc.). Container-level cap drops kept; that's the real blast-radius reduction. ([1db71ca](https://github.com/sislelabs/kuso/commit/1db71cab57d6f3f4bf375082b646eae946e0fc72))
- Fix(kaniko): grant CHOWN/DAC_OVERRIDE/FOWNER/SETUID/SETGID — drop ALL killed every build at base-image rootfs unpack ('chown /etc/gshadow: operation not permitted'). allowPrivilegeEscalation:false kept so no setuid escape; kaniko's own user-ns sandbox contains the rest. ([73e22f3](https://github.com/sislelabs/kuso/commit/73e22f3393fe056fd20fb971dde8ebdf98001120))
- Fix(kusobuild): pod-level fsGroup only, no runAsUser cascade — env-detect needs root to apk add ripgrep/jq, cache-init needs UID 1000, kaniko needs root. Previous pod-level runAsUser:1000 broke env-detect (exit 99 from apk add EACCES on /etc/apk). ([b44e72d](https://github.com/sislelabs/kuso/commit/b44e72dfee8fac7bb173af1bc2264bf261061cf9))
- Fix(kusobuild): drop the root-only chmod in cache-init; fsGroup already grants write on the dirs we mkdir. Non-owner chmod against the PVC mount point exited non-zero and killed every build. ([993bd24](https://github.com/sislelabs/kuso/commit/993bd246b342903b530b4be8fb87b6e855603f3c))
- Fix(kusobuild): pod-level fsGroup+UID so cache PVC mounts writable by cache-init (UID 1000). Previous runs created the PVC under root via kaniko's UID 0, and the next run as UID 1000 couldn't mkdir under /cache. ([6b621dc](https://github.com/sislelabs/kuso/commit/6b621dc41a32d8c1950aa2ab0a5ac74167295059))
- Fix(s3 addon): pin HOME=/tmp + emptyDir for mc client config — running as non-root UID 1001 defaulted HOME to /, mkdir /.mc EACCES. ([0341625](https://github.com/sislelabs/kuso/commit/03416258ae5658014677f197f3cb02a9231ffb46))
- Fix(addons): pod-security UID/GID for each addon kind so runAsNonRoot ([75ab77f](https://github.com/sislelabs/kuso/commit/75ab77fb1c67e6b09ae734dc75f1c09c237fea6e))
- Fix(operator): drop legacy Kind=Kuso watch — entire reconcile loop ([e2cae84](https://github.com/sislelabs/kuso/commit/e2cae845df5a2395924f6cb9dbc5ff5a87b49206))
- Fix(deploy): pin operator to v0.9.59 + bump memory limit to 512Mi ([cb75ec9](https://github.com/sislelabs/kuso/commit/cb75ec9840b560da1de3a3234638a0c7b43ca114))
- Fix(install.sh): pin operator default to v0.9.59 (last actually-built tag); v0.9.60 release.sh decided 'operator unchanged' and pinned release.json to .59. The default here was stale and caused a fresh install to ImagePullBackOff on the operator deployment. ([bc73e6a](https://github.com/sislelabs/kuso/commit/bc73e6a843aa124b4aec77de8e6bcd47b338b195))
- Fix(postgres-dsn-stamp): add RBAC for services + drop dead -app rule ([078c05c](https://github.com/sislelabs/kuso/commit/078c05c2ecfcbc43e83da4683aef05a351735a54))
- Fix(postgres-dsn-stamp): read from kuso-postgres-conn, not -app ([39bc074](https://github.com/sislelabs/kuso/commit/39bc0748e5ee3a6da9a0f1bdb1b48e9e5057052b))
- Fix(deploy): use alpine/k8s:1.30.4 not rancher/kubectl:v1.30.4 ([04d08c3](https://github.com/sislelabs/kuso/commit/04d08c37ab3f7eeccd2230d70230faef2d88c7f3))
- Fix(deploy): replace bitnami/kubectl:1.30 (deprecated, pulled from ([7725355](https://github.com/sislelabs/kuso/commit/7725355133be688554695d2ea3688902fb01d842))
- Fix(logs): build pod logs work via REST tail + add --build CLI flag ([399e9f8](https://github.com/sislelabs/kuso/commit/399e9f8a10928dcd4f9b1d045ffe3daf8eae3880))

## [0.9.60] — 2026-05-10

### 🐛 Bug Fixes
- Fix: apply scoped to project + CLI image-runtime + skill accuracy ([f91c05d](https://github.com/sislelabs/kuso/commit/f91c05d4f4c696c5858fe9dd4545d60355feba32))

## [0.9.59] — 2026-05-10

### Other
- Skill: drop-in kuso skill for Claude Code ([bdff589](https://github.com/sislelabs/kuso/commit/bdff58943583091a1e9d5158836443021eb5d4dd))
- Hardening pass: pod-security, RBAC, CSRF, multi-ns logs, mobile incident ([921cc8e](https://github.com/sislelabs/kuso/commit/921cc8e2b65eaa40f9de5737094538b15296def5))

### 📝 Docs
- Docs: surface "set your app's URL env var" hint on custom-domains ([fb2c8a8](https://github.com/sislelabs/kuso/commit/fb2c8a81c5c994c6301a01b461411afb537f953d))

## [0.9.58] — 2026-05-08

### 🐛 Bug Fixes
- Fix two regressions ([8175f66](https://github.com/sislelabs/kuso/commit/8175f66d9341e82d4b04dbfb0e221a00a752e481))

## [0.9.57] — 2026-05-08

### Other
- Build: lighter kaniko + capture OOMKilled in failure reason ([1eb725c](https://github.com/sislelabs/kuso/commit/1eb725cc155113740556204d2b82cf19ce56cdcb))

## [0.9.56] — 2026-05-08

### Other
- Ux: drop redeploy split-button + widen settings rows ([8a611f2](https://github.com/sislelabs/kuso/commit/8a611f21cedfb42eda8d5d080458ce1a83ed21c1))

## [0.9.55] — 2026-05-08

### Other
- Gh: smarter, more resilient build-trigger flow ([87f096c](https://github.com/sislelabs/kuso/commit/87f096c7679b77418cf8c2993bde42355aeef315))

## [0.9.54] — 2026-05-08

### Other
- Ux: deep review pass — 20 fixes across surface ([e1af028](https://github.com/sislelabs/kuso/commit/e1af028568f80213f08ab8bb2767264a0fa6f729))

## [0.9.53] — 2026-05-08

### 👷 CI
- Ci: register react-hooks plugin + fix 22 lint errors ([00ebda9](https://github.com/sislelabs/kuso/commit/00ebda9591f94d2de8d9f1aea15f720877983b11))

## [0.9.52] — 2026-05-08

### 🐛 Bug Fixes
- Fix(env-switcher): always set ?env=<name>, even for production ([be2a0df](https://github.com/sislelabs/kuso/commit/be2a0df975a2655768d9033c8bc63dd0c3667e57))

## [0.9.51] — 2026-05-08

### 🐛 Bug Fixes
- Fix(env-switcher): rows are real <a href> links ([2b9e3e7](https://github.com/sislelabs/kuso/commit/2b9e3e730df61a7f4a3b06b47f5a2771f7a701c8))

## [0.9.50] — 2026-05-08

### 🐛 Bug Fixes
- Fix(env-switcher): roll-our-own dropdown, both directions work ([83754f5](https://github.com/sislelabs/kuso/commit/83754f508c8b172bbd43cd9641d98776df011188))

## [0.9.49] — 2026-05-08

### 🐛 Bug Fixes
- Fix(ui): drop discard-changes prompt + plain-button env switcher ([7e93fba](https://github.com/sislelabs/kuso/commit/7e93fbadb41cd942cedf9ef27d4fd17a0c797e1f))

## [0.9.48] — 2026-05-08

### 🐛 Bug Fixes
- Fix(envs): clone service envVars too; switcher click; pulse on running build ([16fa437](https://github.com/sislelabs/kuso/commit/16fa437f866c0ebe2442ac680f2d95633e83c2d3))

## [0.9.47] — 2026-05-08

### 🐛 Bug Fixes
- Fix(envs): cloned env CR uses -production suffix, not bare service name ([9690b97](https://github.com/sislelabs/kuso/commit/9690b974399d6e8f05ef7d0a626845ab05393f7e))

## [0.9.46] — 2026-05-07

### 🐛 Bug Fixes
- Fix(envs): clone sibling URLs + image, dedupe env CR name + host ([2340910](https://github.com/sislelabs/kuso/commit/23409102017b1181940f2ad8d838e50206fed2eb))

## [0.9.45] — 2026-05-07

### ✨ Features
- Feat(envs): non-prod banner + per-env branch input + previews copy ([241c295](https://github.com/sislelabs/kuso/commit/241c295790a5547b8484c7758fbab11bc3e87f15))

## [0.9.43] — 2026-05-07

### ✨ Features
- Feat(envs): project-level environment groups with addon mirroring ([335740a](https://github.com/sislelabs/kuso/commit/335740a96793dda30e0359deb040592ab39bf774))
- Feat(settings/github): rich App status with installations + repo coverage ([807f394](https://github.com/sislelabs/kuso/commit/807f394fb7cbc90e2c576d0da2ae1ec9e32b204d))

## [0.9.42] — 2026-05-07

### 🐛 Bug Fixes
- Fix(canvas): status border honors prod pod, not pending/queued builds ([8da4a40](https://github.com/sislelabs/kuso/commit/8da4a40fadc5eac691a461f37246ea2e27ee9f9e))

## [0.9.41] — 2026-05-07

### 🐛 Bug Fixes
- Fix(deep-review-5): close 22 scalability + UX findings from second deep review ([b46d532](https://github.com/sislelabs/kuso/commit/b46d5327e5d1a12e523b28f72c6d29eab48b0add))

## [0.9.40] — 2026-05-07

### ✨ Features
- Feat(notifications): clear-all button in the bell dropdown ([6b7f30d](https://github.com/sislelabs/kuso/commit/6b7f30dd42a04873af4158dc1bd3dbdd445c6bfa))

### 🐛 Bug Fixes
- Fix(metrics-scrape): rotate kuso-server too; clamp Prometheus secret mount ([6be3b97](https://github.com/sislelabs/kuso/commit/6be3b97488601f0992c529db10afc16dddea41e9))
- Fix(deep-review-4): close trailing items from the deep-review batch ([8fe1050](https://github.com/sislelabs/kuso/commit/8fe1050dc7796010aa710aa1211361f52c43cd6c))
- Fix(deep-review-3): close audit findings from post-batch review ([0f59f9a](https://github.com/sislelabs/kuso/commit/0f59f9a66847d7a9749ab591c24e25e4f367b7fb))
- Fix(deep-review-2): CNPG default, real backup/restore, token invalidation, settings UX ([405167d](https://github.com/sislelabs/kuso/commit/405167d8692d277f57d413215d291a99c8123de1))
- Fix(deep-review): close ~30 audit findings across data, kube, security, UX ([c06ce05](https://github.com/sislelabs/kuso/commit/c06ce0536c1dae3c7c0ee2f7430caf67a6f3b622))
- Fix(addons): unbreak helm parse — \${{ }} in comments tripped Go templates ([6ab3416](https://github.com/sislelabs/kuso/commit/6ab3416f3aec68bf0b6a1a99679ac2c99ccce6eb))

### 🧪 Tests
- Test(kube): refresh CRD golden snapshots for v0.9.39 ([1589cdf](https://github.com/sislelabs/kuso/commit/1589cdffb734affbc364ba7a96fc0f5cd9c189d6))

## [0.9.39] — 2026-05-07

### ✨ Features
- Feat(addons): ship Mailpit + NATS + MeiliSearch + ClickHouse ([28beb25](https://github.com/sislelabs/kuso/commit/28beb259f6ac99e193ed0bde6f61b705bf4fd973))

## [0.9.37] — 2026-05-07

### ✨ Features
- Feat(ha): kuso-server runs on worker nodes via kuso-k3s-token Secret ([b38b024](https://github.com/sislelabs/kuso/commit/b38b024d1c419fbccf4683ca0bced8ea6cfeb4dd))

### 📝 Docs
- Docs: reposition kuso as multi-node, Postgres-backed, HA-capable ([b273e19](https://github.com/sislelabs/kuso/commit/b273e19a24d1aeb63004138c63081bc9013ce823))

## [0.9.36] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): chart-level no-op gate stops resurrection of done builds ([11905de](https://github.com/sislelabs/kuso/commit/11905dedaf7269eeec46173411e5588ee7cbd121))

## [0.9.35] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs): copy-friendly build logs ([14a143e](https://github.com/sislelabs/kuso/commit/14a143e96b61ca9255b8dfd81b495928c7dd2c4c))

## [0.9.34] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): tighten pending→running chip latency ([c1d9f2d](https://github.com/sislelabs/kuso/commit/c1d9f2dd420cb7beed9a791279abbd153ab48afe))

## [0.9.33] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): GitHub installation falls back to service-level ([ab18a4d](https://github.com/sislelabs/kuso/commit/ab18a4dcb4267319f8b548aacebcdf5d82a8c1d4))

## [0.9.32] — 2026-05-07

### 🐛 Bug Fixes
- Fix(env-dialog): branch field references the picked service's repo ([2ef3bdb](https://github.com/sislelabs/kuso/commit/2ef3bdb1336caabaa4280f7b07f4a1cfe0b74bda))

## [0.9.31] — 2026-05-07

### 🐛 Bug Fixes
- Fix(settings/builds): preset cards show real headroom math ([d713682](https://github.com/sislelabs/kuso/commit/d713682504dde1b12a3755590fcc5040efa5e965))

## [0.9.30] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): queue at cap-hit instead of returning 409 ([bc94b57](https://github.com/sislelabs/kuso/commit/bc94b57e9566d2a907536a684ac8d2921b50a762))

## [0.9.29] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): orphaned cancelled-build pods don't block the cap ([f6cfab8](https://github.com/sislelabs/kuso/commit/f6cfab87c4437a3419aa873f9f297bb5a9369f07))

## [0.9.28] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs): swallow transient "container is waiting" lines while build pod boots ([9b79da2](https://github.com/sislelabs/kuso/commit/9b79da226252325f4af09aeb7164d76e9f4a3629))

## [0.9.27] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): flag rolloutPending during helm-operator reconcile lag ([7d20d89](https://github.com/sislelabs/kuso/commit/7d20d890c44decd3404a2167bb47e803f04b4dcd))

## [0.9.26] — 2026-05-07

### ✨ Features
- Feat(chart): zero-downtime env rollouts with readinessProbe + maxSurge=1 ([5968328](https://github.com/sislelabs/kuso/commit/5968328d93a327157c91c7cd6461efdff4786fef))

### 🐛 Bug Fixes
- Fix(drift-banner): rolling-out beats out-of-date; honest copy ([9b1aea4](https://github.com/sislelabs/kuso/commit/9b1aea42d66b6d76d8ff31e4032d8fafa66e03d4))

## [0.9.25] — 2026-05-07

### 🐛 Bug Fixes
- Fix(env-editor): banner only fires from local save, never from server-side lastRolloutAt ([aa8ed34](https://github.com/sislelabs/kuso/commit/aa8ed34cebd417e98b28dc3dc93f721314798cef))

## [0.9.24] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): only emit lastRolloutAt when there's a recent actual edit ([d76cfa7](https://github.com/sislelabs/kuso/commit/d76cfa71432c422827686ed10f8913d2f797fed2))

## [0.9.23] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): banner survives refresh + ACTIVE chip flips on build success ([eed249c](https://github.com/sislelabs/kuso/commit/eed249ceeb4aef8dc8923b4d3c6f4247e00514ae))

## [0.9.22] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): pod-creation-time vs last-spec-edit makes badge survive refresh ([7c34dfd](https://github.com/sislelabs/kuso/commit/7c34dfd699f236cdf1a0729bc8967a2dc9799e59))

## [0.9.21] — 2026-05-07

### 🐛 Bug Fixes
- Fix(env-editor): sticky 60s banner after save so users see rollout signal ([ceadfc2](https://github.com/sislelabs/kuso/commit/ceadfc21e5903c1abe0cc180f2a8a4613e276939))

## [0.9.20] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): compare env CR spec against running pod, not deployment template ([03b7180](https://github.com/sislelabs/kuso/commit/03b71803ed4269c268b92744fdfc2c21441a4dfb))

## [0.9.19] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): derive RolloutPending from Deployment, not env-CR observedGeneration ([1886e20](https://github.com/sislelabs/kuso/commit/1886e200171265b4d2ccc191a606354f3480ad7f))

## [0.9.18] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs/builds): cancel survives operator restart, friendlier pod-not-found ([4765d5d](https://github.com/sislelabs/kuso/commit/4765d5de35a697420b08a02f5246fcd9e0ae64d9))

## [0.9.17] — 2026-05-07

### 🐛 Bug Fixes
- Fix(http): make statusRecorder a Hijacker so WS upgrades work ([7559343](https://github.com/sislelabs/kuso/commit/7559343553243015d6239e3db888eeec52a6e1d0))

## [0.9.16] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs): clean WS close + suppress reconnect after end-of-stream ([3caf459](https://github.com/sislelabs/kuso/commit/3caf459ffbdc3039fe4498972113bcb8c7d428e6))

## [0.9.14] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): correct env label key (env, not env-kind) ([31c41f6](https://github.com/sislelabs/kuso/commit/31c41f6856c39964fc90668fbd87fbf09921b478))

## [0.9.13] — 2026-05-07

### 🐛 Bug Fixes
- Fix: tab padding, settings-row hint overlap, drift label-selector miss ([b63d55d](https://github.com/sislelabs/kuso/commit/b63d55da4db2b48d72c6b753f469e0d36b662623))

## [0.9.12] — 2026-05-07

### 🐛 Bug Fixes
- Fix: env editor focus loss, build-log "connection lost", drift invalidate-on-save ([46c62f1](https://github.com/sislelabs/kuso/commit/46c62f15aa2db6eb2124a97b4e613a2f0cc67670))

## [0.9.11] — 2026-05-07

### ✨ Features
- Feat(drift): compare env CR ↔ live deployment, surface "out of date" ([71787c8](https://github.com/sislelabs/kuso/commit/71787c851d8c8e83d18ae03fafb6a9b72aafe70b))

### 🐛 Bug Fixes
- Fix(kusoproject): quota.enabled default → false ([26b4735](https://github.com/sislelabs/kuso/commit/26b4735a5f5a8233dda5ebbbbea90c7fda9423fd))

## [0.9.10] — 2026-05-07

### 🐛 Bug Fixes
- Fix: NetworkPolicy podSelector cluster wipe + audit follow-ups ([219f69b](https://github.com/sislelabs/kuso/commit/219f69ba1b868d24e1ca8ffa4ac6503965b5de08))

## [0.9.9] — 2026-05-06

### ✨ Features
- Feat: parallel-run sweep — leader election, ha addon, node bootstrap, metrics, network policies ([f8edacd](https://github.com/sislelabs/kuso/commit/f8edacd9ac395ae730a8714854a01157a8d2f7fe))

### 🐛 Bug Fixes
- Fix: T1-E + T2-A + T2-C + T2-D + T2-F + T2-H + T2-K + T2-J + S-8 + log search bug + perf hardening ([73cbded](https://github.com/sislelabs/kuso/commit/73cbded8d42b0e782115a4230d41d19b17b40d53))
- Fix: triage T1 (concurrent builds, RBAC gap, project cascade, addon retain) + perf hardening ([5b7cf6c](https://github.com/sislelabs/kuso/commit/5b7cf6c1a48eb74ad466342b38cb4e07140fffeb))
- Fix: NotificationsButton conditional-hook bug + stale audit comment ([95f3859](https://github.com/sislelabs/kuso/commit/95f3859c322c9f28664939d2cb24c160bc0d7d95))
- Fix(security): rework after audit re-review ([55d6d9f](https://github.com/sislelabs/kuso/commit/55d6d9f23fbd3fb165d6db1f6b37e9321f3372ef))
- Fix(security): triage audit's P0 + P1 findings ([01e7e03](https://github.com/sislelabs/kuso/commit/01e7e03c8c1ac52e7f55d2ba5a2c3780ca7cd0c6))
- Fix(env): per-var edits now propagate to env CR + drift indicator ([c6300e6](https://github.com/sislelabs/kuso/commit/c6300e614f0847523c70943301c5533d5f4ec642))
- Fix(security): P0-1 BackupsHandler — gate all six methods ([ff54cef](https://github.com/sislelabs/kuso/commit/ff54cef58a94e46dfcdee63e574ca2d4ee408db5))
- Fix(security): plug audit P0s — auth gates, redirect, signing, broken delete ([96e46b5](https://github.com/sislelabs/kuso/commit/96e46b524aa313323d9cafad2078a2aaef6562fc))

## [0.9.8] — 2026-05-06

### ✨ Features
- Feat(env): auto-detect missing env vars at build + crash time ([b49fb81](https://github.com/sislelabs/kuso/commit/b49fb813736160850e1a51d083fc375dd853ff75))

## [0.9.7] — 2026-05-06

### 🐛 Bug Fixes
- Fix(domains): use Mozilla public-suffix list for FQDN check + skip stable nixpacks ship ([e2c96fe](https://github.com/sislelabs/kuso/commit/e2c96fe21c39f048110188049b6c7454d6fc5ad9))

## [0.9.6] — 2026-05-06

### 🐛 Bug Fixes
- Fix(domains): reject non-public FQDNs at edit + filter from ingress TLS ([7ed6465](https://github.com/sislelabs/kuso/commit/7ed6465f03603a3183721c56f409be7225940b10))

## [0.9.5] — 2026-05-06

### 🐛 Bug Fixes
- Fix(networking): auto-inject PORT, propagate baseDomain, audit cleanup ([db70d7b](https://github.com/sislelabs/kuso/commit/db70d7be18f1b73bc781d64aa4ae4c52ceb253bd))

## [0.9.4] — 2026-05-06

### 🐛 Bug Fixes
- Fix(projects): live-services count was inflated by desired>0 ([306937b](https://github.com/sislelabs/kuso/commit/306937bc4c7205bef2d28ed3ff492fe9c3e70426))

## [0.9.2] — 2026-05-06

### ✨ Features
- Feat(settings): admin-tunable build resources + concurrency cap ([22f8564](https://github.com/sislelabs/kuso/commit/22f856474c03ecb9cdc613a1d7f983cdd85762a9))

### 🐛 Bug Fixes
- Fix(builds): bump kaniko memory limit 1Gi → 2Gi for nixpacks snapshots ([99edb92](https://github.com/sislelabs/kuso/commit/99edb9246bc8a9619bd9e15f8b4b3711a5d3b179))

## [0.9.1] — 2026-05-05

### 🐛 Bug Fixes
- Fix(install): kusocrons CRD + eager PriorityClass + pod-create race ([aa9de32](https://github.com/sislelabs/kuso/commit/aa9de32b951ad96c745449e890e5981923c2d72a))
- Fix(install): drop Secret block from postgres.yaml ([cc9ad85](https://github.com/sislelabs/kuso/commit/cc9ad8552f3c7d22c7cc8e8b8825ad2301d4f4a2))

## [0.9.0] — 2026-05-05

### Other
- Release sign + build node pool + CRD schema golden + parity check ([367c0c2](https://github.com/sislelabs/kuso/commit/367c0c2301b6a336319e9c14cd4e1e6f3d6c5092))
- Hygiene: R4 R5 S6 S7 S10 from the v0.8.13 audit ([98198cf](https://github.com/sislelabs/kuso/commit/98198cfd5ac21853d847658323e24ad1e755fc13))
- Deploy: postgres StatefulSet + RollingUpdate for kuso-server ([1a277e0](https://github.com/sislelabs/kuso/commit/1a277e0834c6de8629bab128bb099dc7813b58e1))
- Db: switch from SQLite to Postgres ([5fd2139](https://github.com/sislelabs/kuso/commit/5fd2139b18327fbfc655c784a32db5c6566df5de))

### ✨ Features
- Feat(web): Errors tab on the service overlay ([bf1642a](https://github.com/sislelabs/kuso/commit/bf1642a7e7ed61fa815fd5d1f415c6e2dd9b32d6))
- Feat: Sentry-style error feed for deployed services ([295ee3b](https://github.com/sislelabs/kuso/commit/295ee3b5b07fc93288ae913303cf26460e0c433d))

## [0.8.13] — 2026-05-05

### Other
- Hardening(security+resilience): authz, ssrf, cancel-respawn, sig-prep ([566a353](https://github.com/sislelabs/kuso/commit/566a353ea2033b35ea6ada4d2bd3b4ce3fde3f98))

## [0.8.12] — 2026-05-05

### 🐛 Bug Fixes
- Fix(builds): admission counts legacy-labelled pods + cap kaniko at 1Gi ([2802438](https://github.com/sislelabs/kuso/commit/280243889f4841acb0a89c8d07748c9760e1ef77))

## [0.8.11] — 2026-05-05

### 🐛 Bug Fixes
- Fix(canvas): age badge shows latest-build age, not env-CR age ([fd96df0](https://github.com/sislelabs/kuso/commit/fd96df01b4e2f75246b71191eb0123523e626dfa))

## [0.8.10] — 2026-05-05

### Other
- Resilience(builds+platform): cluster-truth admission + auto-harden ([a8f5306](https://github.com/sislelabs/kuso/commit/a8f5306430ef887217c6b550447403d70735dd81))

## [0.8.9] — 2026-05-05

### Other
- Hardening(builds): close TOCTOU, deflake retention, drop spoof surface ([5019498](https://github.com/sislelabs/kuso/commit/5019498ab4045d03f7a422b36b122fda23e15c75))

### ⚡ Performance
- Perf(builds): persistent /nix store + lang dep cache + baked nixpacks image ([c1cd7a7](https://github.com/sislelabs/kuso/commit/c1cd7a7fbfd6bbe82fc0af3aa23b16ea73027b33))

## [0.8.8] — 2026-05-05

### 🐛 Bug Fixes
- Fix(builds): gate queued-build kaniko Job on spec.image, not operator ([b42c0ea](https://github.com/sislelabs/kuso/commit/b42c0eaf6b9a05fbca9c2c5125997df0491862b3))

## [0.8.7] — 2026-05-05

### ✨ Features
- Feat(builds): real queue + trigger context + pod-phase log frames ([665177a](https://github.com/sislelabs/kuso/commit/665177abe93cfb175c785f2561d7fe7fbbd487a4))

## [0.8.6] — 2026-05-05

### ✨ Features
- Feat(builds): coolify-style deployment lifecycle (cancel, dur, log archive) ([5ba3d0b](https://github.com/sislelabs/kuso/commit/5ba3d0b71663750390eefede98df08e4debe0352))

## [0.8.5] — 2026-05-05

### 🐛 Bug Fixes
- Fix(cleanup): skip pods+jobs owned by KusoBuild CRDs ([569c91e](https://github.com/sislelabs/kuso/commit/569c91eef1b0efe49bbb77d8031057846ed7984a))

## [0.8.4] — 2026-05-05

### ✨ Features
- Feat: kuso-server resilience pack + cluster cleanup endpoint ([bdca9f3](https://github.com/sislelabs/kuso/commit/bdca9f3f1cb8666abd771f47feabd1ed5295b45a))

## [0.8.3] — 2026-05-05

### 🐛 Bug Fixes
- Fix(canvas+ui): cron side panel, neutral border, uptime fallback, ([4f83fdd](https://github.com/sislelabs/kuso/commit/4f83fdd2fef24ac3d19da4ceddcae2d7fe203705))

### 🧹 Chores
- Chore: post-review batch 2 — backup default, golden tests, delta ops, shared-addons doc ([8105a92](https://github.com/sislelabs/kuso/commit/8105a9264c8e1b14c322cfe0ca2772237fcbd995))

## [0.8.1] — 2026-05-05

### ✨ Features
- Feat: mobile UX + cron edit overlay + CLI parity for v0.8 ([00aa529](https://github.com/sislelabs/kuso/commit/00aa5291942f09f2fd0b09ac83b08debd5bfed57))
- Feat: cron canvas node + friendly schedule picker + MinIO addon ([762fca6](https://github.com/sislelabs/kuso/commit/762fca64cfbd6d54f90c8b4a3b28c25593957223))

### 🧹 Chores
- Chore: import other-agent changes — informer cache + docs + LE-prod default ([8c1a09d](https://github.com/sislelabs/kuso/commit/8c1a09d435d74e4cd9762a3204ce7a24372d32ff))

## [0.8.0] — 2026-05-05

### ✨ Features
- Feat(services): internal-only toggle skips Ingress ([882d516](https://github.com/sislelabs/kuso/commit/882d5161d64dcc4ed9067bcc27cc77e0c8e906ce))

## [0.7.56] — 2026-05-05

### ✨ Features
- Feat: canvas custom-domain URL + project-level always-on toggle ([37d5b7a](https://github.com/sislelabs/kuso/commit/37d5b7a7b2a477e257eb64f7644d86013eae31bb))

## [0.7.55] — 2026-05-05

### ✨ Features
- Feat(addons): instance dropdown lists registered shared servers ([3e8f7ee](https://github.com/sislelabs/kuso/commit/3e8f7eed42eb8a29b38ea71dd0b68c1ffe5b281b))

## [0.7.54] — 2026-05-05

### ✨ Features
- Feat(addons): backup schedule + retention via API + UI ([9c24ef5](https://github.com/sislelabs/kuso/commit/9c24ef57bc3f0fd6d8d5588a0ed0211480531a4a))

## [0.7.53] — 2026-05-05

### 🐛 Bug Fixes
- Fix(s3-backup): restore reads conn from <release>-conn Secret ([e09191e](https://github.com/sislelabs/kuso/commit/e09191eeb0b908e2361875c2a8b6344980fbb997))
- Fix(s3-backup): three bugs found while testing against a self-hosted S3 ([708b9fe](https://github.com/sislelabs/kuso/commit/708b9fe457c2c64c6c3fd8cc1327284c21997538))

## [0.7.52] — 2026-05-05

### 🐛 Bug Fixes
- Fix(envvars): reserve PORT / HOSTNAME / KUBERNETES_* ([8ed7039](https://github.com/sislelabs/kuso/commit/8ed7039bfb1531eb9bf6d5a3717dbd43be5f3a90))

## [0.7.50] — 2026-05-05

### ✨ Features
- Feat(crd): allow KusoEnvironment.spec.additionalHosts ([c8c66b5](https://github.com/sislelabs/kuso/commit/c8c66b5cb81c1296f21caf0514fdd6f451b2175a))
- Feat(domains): end-to-end custom domain support ([cfb069e](https://github.com/sislelabs/kuso/commit/cfb069e7fcb351676452cf3d4f5e6a008a6ad49c))

## [0.7.49] — 2026-05-05

### 🐛 Bug Fixes
- Fix(settings): persistent save errors + add/remove domains list ([21d433d](https://github.com/sislelabs/kuso/commit/21d433d6eaee19263a7e341c398bf8414ccf7cf1))

## [0.7.48] — 2026-05-05

### Other
- Ui(buttons): lighten primary CTA in light mode ([1c6ea01](https://github.com/sislelabs/kuso/commit/1c6ea0191d504c783b75689611ccf03777051cb6))

## [0.7.47] — 2026-05-05

### 🐛 Bug Fixes
- Fix(invite): generalize parsePathname so /invite/<token> resolves ([90d3c56](https://github.com/sislelabs/kuso/commit/90d3c56603e3efecac5361a5becd11bd3ff1f7c3))

## [0.7.46] — 2026-05-05

### 🐛 Bug Fixes
- Fix(invite): read token from URL pathname, not Next's build placeholder ([d49df93](https://github.com/sislelabs/kuso/commit/d49df93fb9c3e2b406ae4bfbdd5b763dace18af1))

## [0.7.45] — 2026-05-04

### 🐛 Bug Fixes
- Fix(envvars): keep PORT in the ref picker ([49cb37c](https://github.com/sislelabs/kuso/commit/49cb37c883bac2254798112ace6fd1da988fffa3))

## [0.7.44] — 2026-05-04

### ✨ Features
- Feat: service display name + slim env-ref picker ([3903a12](https://github.com/sislelabs/kuso/commit/3903a124badfd719b1ba4ca639be24afc144c069))

## [0.7.43] — 2026-05-04

### ✨ Features
- Feat(canvas): drag-to-connect + PUBLIC_URL/PUBLIC_HOST refs ([3e55589](https://github.com/sislelabs/kuso/commit/3e555890f2b56305ff1df1ad9b0addb327ec7349))

## [0.7.42] — 2026-05-04

### ✨ Features
- Feat(updates): add manual "Check for updates" button ([593f918](https://github.com/sislelabs/kuso/commit/593f918ad9cee62851968bce2990767b6641d6d5))

## [0.7.41] — 2026-05-04

### 🐛 Bug Fixes
- Fix(projects): propagate service-level port + envVars to environments ([28db47d](https://github.com/sislelabs/kuso/commit/28db47d638f381f1fc89830e6471115c017b703c))

## [0.7.40] — 2026-05-04

### ✨ Features
- Feat(builds): supersede in-flight builds when a new one starts ([da1bd30](https://github.com/sislelabs/kuso/commit/da1bd3070bd4ff4b07c41cc2ac97f2b37df4f1eb))

## [0.7.39] — 2026-05-04

### 🔨 Refactors
- Refactor: split monoliths + extract db helpers ([432bda7](https://github.com/sislelabs/kuso/commit/432bda727b69bf4cbcd27d151ee11e51a1f75161))

## [0.7.37] — 2026-05-04

### Other
- Ui(canvas): uptime in header (bigger), build line in footer next to replicas ([3e83801](https://github.com/sislelabs/kuso/commit/3e83801bd030e2cdcd3dbb61faa657e154123a27))

## [0.7.36] — 2026-05-04

### Other
- Ui: notification click-through, service node build line, square inputs ([61d9b57](https://github.com/sislelabs/kuso/commit/61d9b574d672c4b869c40a05b4ffd6ad0f504172))

### ✨ Features
- Feat(builds): multi-language toolchain detection + nixpacks default ([4316098](https://github.com/sislelabs/kuso/commit/43160985cefa15653874e36b3152a9801a7390f3))

### 🐛 Bug Fixes
- Fix(builds): bake GOTOOLCHAIN into Dockerfile via sed (kaniko ignores --env at runtime) ([2615db5](https://github.com/sislelabs/kuso/commit/2615db5f51c855862781d90e67b9e820b7393f51))

## [0.7.34] — 2026-05-04

### 🐛 Bug Fixes
- Fix(builds): pin GOTOOLCHAIN to detected go.mod version ([0e41a0d](https://github.com/sislelabs/kuso/commit/0e41a0d2555ffbf0725b11dae244e4b43950c50e))

## [0.7.33] — 2026-05-04

### Other
- Canvas: fold latest-build state into service-node color ([a24ea8b](https://github.com/sislelabs/kuso/commit/a24ea8bd97d8d2b56968d0392c0b0baa71fae142))

## [0.7.32] — 2026-05-04

### 🐛 Bug Fixes
- Fix(canvas): zero-replicas wins over stale phase=building (showed yellow on failed services) ([4e9b6a4](https://github.com/sislelabs/kuso/commit/4e9b6a4425cfb507bba1c63c024a335457a64980))

## [0.7.31] — 2026-05-04

### Other
- Ui+build: failed canvas state, building yellow, input bg, themed toaster, nixpacks Go ([4a0bc4e](https://github.com/sislelabs/kuso/commit/4a0bc4ee42751fd58109a5b826d9379d81975921))

## [0.7.30] — 2026-05-04

### Other
- Ui: default Button variant is now sage (positive action) ([d24c2e4](https://github.com/sislelabs/kuso/commit/d24c2e40f703238932873b8145986ed174e39fd7))

## [0.7.29] — 2026-05-04

### Other
- Ui: drop ACTIVE pill, replicas color by load, add uptime + addon info ([b13c3e6](https://github.com/sislelabs/kuso/commit/b13c3e6c59fb3a74caf01d98c909a41cd661ef94))

## [0.7.28] — 2026-05-04

### Other
- Ui: orange (#EB6534) is now the universal accent ([bee5457](https://github.com/sislelabs/kuso/commit/bee54575dde6fd1a981a750663e2867cae6fcb42))

## [0.7.27] — 2026-05-04

### Other
- Ui: warm near-black ground (#131200) + slate/sage accents + orange action ([6d614a1](https://github.com/sislelabs/kuso/commit/6d614a108b48870b9abf54fb86996711172612c1))

## [0.7.26] — 2026-05-04

### Other
- Ui: midnight-navy (#011627) surfaces + half-height addon nodes ([1fa6892](https://github.com/sislelabs/kuso/commit/1fa6892d75cf39be702cf8e06f8847bc7f2708f5))

## [0.7.25] — 2026-05-04

### Other
- Ui: two-tier CTA system — orange primary, slate-blue secondary, thicker canvas borders ([085649e](https://github.com/sislelabs/kuso/commit/085649e9337b939a594ce8928823bfe774221a81))

## [0.7.24] — 2026-05-04

### Other
- Ui: solid CTAs use orange (palette complement), not slate-blue ([fedf49a](https://github.com/sislelabs/kuso/commit/fedf49a49deaef110e9ed337d129ee21fbf2ec31))

## [0.7.23] — 2026-05-04

### Other
- Ui: solid CTAs use slate-blue + cream, not pale periwinkle ([bdbf4e4](https://github.com/sislelabs/kuso/commit/bdbf4e4905a363f67e276afd293ec5bc9658c278))

## [0.7.22] — 2026-05-04

### Other
- Ui: define --border-strong + brighten dark-mode border tokens ([42377ce](https://github.com/sislelabs/kuso/commit/42377ce91e0269ead0c1bc92303ea22aba4ecf17))

### 🐛 Bug Fixes
- Fix(install): apply deploy/prometheus.yaml so the Metrics tab populates ([6288ed0](https://github.com/sislelabs/kuso/commit/6288ed0257826fad5dda75a3585a87a030435df3))

## [0.7.21] — 2026-05-04

### Other
- Ui: full-palette dark theme + fixed-height canvas nodes ([a8f32b1](https://github.com/sislelabs/kuso/commit/a8f32b1f1885aaecec6f6f6578a5cecce78ed471))

## [0.7.20] — 2026-05-04

### 🐛 Bug Fixes
- Fix(auth): block app-shell render synchronously for pending users (was flashing settings/popovers) ([fcb38ec](https://github.com/sislelabs/kuso/commit/fcb38ecb763ff3b92dcffd8f9dd3d655d69ae38e))

## [0.7.19] — 2026-05-04

### Other
- Release speed + first-OAuth-admin + auto-LE-prod + aubergine palette ([eac6117](https://github.com/sislelabs/kuso/commit/eac6117ca44f22b4dc1860e14a3d6b265aea4938))

### 🧹 Chores
- Chore: track build/{updater,backup}/ Dockerfile sources (was being swept by /build/ ignore) ([2ae94ba](https://github.com/sislelabs/kuso/commit/2ae94ba0cec66ce5600550fa59dd17a73f41b1df))

## [0.7.18] — 2026-05-04

### 🐛 Bug Fixes
- Fix(config): /api/auth/methods detects GitHub via App fallback too ([279895f](https://github.com/sislelabs/kuso/commit/279895f9c364f7d9b211f672ecfd807ace45ef2b))

## [0.7.17] — 2026-05-04

### Other
- Security: close cross-tenant + admin authz gaps from full-project review ([e96d981](https://github.com/sislelabs/kuso/commit/e96d9814337fe6832cfe7c53fcd4288fc0bf0a4d))

### ⚡ Performance
- Perf: tier-2 scalability fixes (logdb split, build cap, operator concurrency, registry gc) ([31b4dbc](https://github.com/sislelabs/kuso/commit/31b4dbc74dec7d95bca04fff0c1b52efc5a59e98))
- Perf: tier-1 scalability fixes (Describe cache, build dedup, async webhook) ([5a499af](https://github.com/sislelabs/kuso/commit/5a499af67f826736eca8ec33dc82f8c4b2e4950f))

### ✨ Features
- Feat(web): brand-aligned palette derived from kuso logo ([c734c2a](https://github.com/sislelabs/kuso/commit/c734c2a60c2cd383cce656c6660b3d253e1177e5))

### 🐛 Bug Fixes
- Fix(release): retry gh release create on transient 502s ([26d3c4a](https://github.com/sislelabs/kuso/commit/26d3c4acc40ba4b385e3f16eef10a07d0f96a90a))
- Fix(release): two-phase GH release upload with retries (resists transient 404/422) ([68d9e98](https://github.com/sislelabs/kuso/commit/68d9e98fd846d37a3cd4234235a1c45bc9e6fb8b))
- Fix(auth,install): GitHub sign-in works without re-pasting creds, HTTP→HTTPS redirect ([7f7c2a2](https://github.com/sislelabs/kuso/commit/7f7c2a29aeee2a07fe9d4e627254c9305e57186d))
- Fix(release): resolve OPERATOR_VERSION before writing release.json ([0b95e30](https://github.com/sislelabs/kuso/commit/0b95e30323c9978b699537b45f325354c5fcc6e3))

## [0.7.16] — 2026-05-04

### 🐛 Bug Fixes
- Fix(release): query ghcr for latest existing operator tag (was guessing wrong) ([d0133cf](https://github.com/sislelabs/kuso/commit/d0133cf6f6adab9db0567e881dc9afe6ff2bab38))
- Fix(release): pin operator image to last actually-built tag ([9ec6255](https://github.com/sislelabs/kuso/commit/9ec6255cb420fc3c6968ac331079df4eb95cb4cc))

## [0.7.15] — 2026-05-04

### ✨ Features
- Feat(updater): bake updater image into release.json + handle nil RawPost body ([9b03b58](https://github.com/sislelabs/kuso/commit/9b03b58f8c3828588fd55baab95a6f2806aa6ec5))

## [0.7.14] — 2026-05-04

### ✨ Features
- Feat(updater): support pinned --version on kuso upgrade + add kuso github configure ([49d2331](https://github.com/sislelabs/kuso/commit/49d2331ced07033045f09fee4cf7b16923e6d74e))

## [0.7.13] — 2026-05-04

### Other
- Release tooling — CI workflow, dry-run, CHANGELOG, cleaner Makefile ([7665dba](https://github.com/sislelabs/kuso/commit/7665dba3d3d945df596166eda74f6cf876f16601))

### 🐛 Bug Fixes
- Fix(release): npm fallback in release.sh + npm cache in CI ([4f498c7](https://github.com/sislelabs/kuso/commit/4f498c7785bd8387b3a9042b0eb1383ca72271d2))
- Fix(release): use --unreleased not --current for GH notes ([cfc611c](https://github.com/sislelabs/kuso/commit/cfc611c028f7d231c25519e7d41b07ce21f21c57))
- Fix(release): gate /healthz check behind dry-run too ([087af19](https://github.com/sislelabs/kuso/commit/087af1965fe2e7d30dfeb3bd5208b5738c77dbfa))

## [0.7.12] — 2026-05-04

### Other
- Install.sh: point users to /settings/github for App setup ([fb47662](https://github.com/sislelabs/kuso/commit/fb476628e8211e2b8ec0ed05f07c64d9620aaa90))

## [0.7.11] — 2026-05-04

### Other
- Go.sum: add transitive deps for remotecommand exec (spdystream, flowrate) ([56a7fb9](https://github.com/sislelabs/kuso/commit/56a7fb967a75b15bd3d881adee2f25c632c8323b))

### ✨ Features
- Feat: v0.3.4 — fix builds, persist canvas, bulk env editor, editable settings ([046e7c7](https://github.com/sislelabs/kuso/commit/046e7c7db8ba98bd0fcbddd9202502e569bfc06b))
- Feat(web): v0.3.3 — drop left sidebar, fold admin items into user menu ([78652fc](https://github.com/sislelabs/kuso/commit/78652fcd07bcfc6e61fe2e4647698b96d4cda2de))
- Feat(web): v0.3.2 — overlay sharpness, denser dropdowns, slim sidebar, profile + projects refresh ([9fbc1a4](https://github.com/sislelabs/kuso/commit/9fbc1a4aea2b8cd6e4f60808eda43dd26c6704fe))
- Feat(web): canvas-only project view, right-click menus, labels-only nodes ([f9af46a](https://github.com/sislelabs/kuso/commit/f9af46ab11441fa7079518230c714cb5e718e4b3))
- Feat(web): header-as-nav + servers in nav + icon-rail sidebar ([fea15fc](https://github.com/sislelabs/kuso/commit/fea15fc618e6f3bc169dd21cd975f4b8f0a3aca8))
- Feat(web): service overlay panel — clicking a service opens an in-page sheet ([e84ae34](https://github.com/sislelabs/kuso/commit/e84ae3430b6a04e678b5ff9ccb8173302a562fc4))

### 🐛 Bug Fixes
- Fix(cli,install): honor KUSO_INSECURE for staging certs + surface reseeded GitHub App ([9e4c334](https://github.com/sislelabs/kuso/commit/9e4c334c966e05bb2ff753151bf56e0a643785a8))
- Fix(install): default KUSO_REF=main and die on CRD failures ([d682fc2](https://github.com/sislelabs/kuso/commit/d682fc2b114751e9669988c36a95a813febc7b92))
- Fix(web): cookie wins over localStorage so post-OAuth handoff isn't blocked by stale token ([b6dc7ad](https://github.com/sislelabs/kuso/commit/b6dc7ad2083577e59e367262abdabe403735c6f1))
- Fix(web): service URL uses short name, canvas zoom + scroll + minimap, sidebar params ([ab526a5](https://github.com/sislelabs/kuso/commit/ab526a5c80ae9062795f262828773919f7e6dca4))
- Fix(web): read dynamic route params from pathname, not the static-export placeholder ([0e55432](https://github.com/sislelabs/kuso/commit/0e5543291cf0eaaa4b106a81ced42967f890a014))
- Fix: repo-picker search + dynamic-segment SPA routing ([5b93d92](https://github.com/sislelabs/kuso/commit/5b93d927dbdbc35d39ce4a2088ef787617867622))
- Fix(web): match server's GithubInstallation wire shape ([69237bd](https://github.com/sislelabs/kuso/commit/69237bde9f961cb72c5c9abf7adc2198cde141e2))
- Fix(spa): resolve Next.js export layout for /projects/new + sibling routes ([30bad0f](https://github.com/sislelabs/kuso/commit/30bad0f8de15b0c2a1663c0b604b164f833afa2c))
- Fix(web): hydrate JWT from cookie on first load after OAuth callback ([4e19008](https://github.com/sislelabs/kuso/commit/4e190081ed633c5cc593be518b55c07850982519))

### 📝 Docs
- Docs: extend CLAUDE.md with architecture cheatsheet + active roadmap ([4aaed3e](https://github.com/sislelabs/kuso/commit/4aaed3e4e0f095bc13f14db4ecb62539a2c211f9))

## [0.2.1] — 2026-05-02

### ✨ Features
- Feat(web): Phase H - cmd palette + landing page ([d513445](https://github.com/sislelabs/kuso/commit/d5134451a8ef5ec31b0d11e5b0a31bf2c07fe170))
- Feat(web): Phase G - canvas (React Flow) ([18541ac](https://github.com/sislelabs/kuso/commit/18541ac0b760527b339e93cb93d9b217b9891398))
- Feat: Phase F - project creation fast path + Next default cutover ([fb7fb8c](https://github.com/sislelabs/kuso/commit/fb7fb8cc53850c23fd7baa1162e4bd3d3689a57b))
- Feat: Phase E - backend additions + var-ref parser ([1596d22](https://github.com/sislelabs/kuso/commit/1596d2270d923c23d5656953f6c5a4e1f825b047))
- Feat: Phase D - WebSocket log streaming ([0a909bf](https://github.com/sislelabs/kuso/commit/0a909bfe93f57d85a67bbbcdec6430b1086973c9))
- Feat(web): Phase C - project/service detail, env vars editor, activity, settings ([bb4c574](https://github.com/sislelabs/kuso/commit/bb4c57489bf213a9ab79d17342c6f2c1fa1c8a30))
- Feat(web): Phase B - app shell + projects list ([8156f78](https://github.com/sislelabs/kuso/commit/8156f78f60de7ded4e229044e6a99b84c9777d4c))
- Feat(server-go): dual-embed legacy + next dists, KUSO_FRONTEND switch ([ead8d5c](https://github.com/sislelabs/kuso/commit/ead8d5c64b701e17266cecebeef9023c9b563475))
- Feat(web): login page with local + GitHub + OAuth2 sign-in ([177a6c5](https://github.com/sislelabs/kuso/commit/177a6c57c68de140a709c66837fcdcba27f293aa))
- Feat(web): AuthGate component and (app) layout ([9d30c24](https://github.com/sislelabs/kuso/commit/9d30c2465eb3fca29362294c7ade6e118d3f1da2))
- Feat(web): auth feature - api, schemas, useSession/useLogin/useSignOut ([5a9a16c](https://github.com/sislelabs/kuso/commit/5a9a16c16246307e4029a8efe8114e784247d63c))
- Feat(web): Logo and ErrorBoundary shared components ([60384e9](https://github.com/sislelabs/kuso/commit/60384e925f0e9fa455814e4846853aac4e3c4dff))
- Feat(web): api-client wrapper with JWT injection and ApiError ([223caab](https://github.com/sislelabs/kuso/commit/223caab7768a5f77d66ee88ac241d4bed384162d))
- Feat(web): root layout with fonts, theme, query client, toaster ([09b2bb5](https://github.com/sislelabs/kuso/commit/09b2bb5a6c7eb71c01f2468b056d4008f259337f))
- Feat(web): tailwind 4 + design tokens + cn helper ([d4c6207](https://github.com/sislelabs/kuso/commit/d4c6207fa336159ccd97e1310c14eee4559baa44))
- Feat(web): initialize Next.js 16 project scaffold ([7477244](https://github.com/sislelabs/kuso/commit/7477244e7b771918fdcc1d6e3e764e25685fd1ba))

### 👷 CI
- Ci: add web/ build job; switch web embed to all: prefix ([5c46bf0](https://github.com/sislelabs/kuso/commit/5c46bf0dabbd6e24c96851f09c55e27bacce22b1))

### 📝 Docs
- Docs: README updates for web/ frontend ([6189587](https://github.com/sislelabs/kuso/commit/61895876b324a4f9cbeb568c291a460fd82bfb6b))
- Docs: implementation plan for Phase A (web/ scaffold + auth) ([4da7462](https://github.com/sislelabs/kuso/commit/4da7462c35985008a6b7177996ba1d40d8e75e76))
- Docs: spec for Next.js frontend rewrite with Railway-style UX ([63d874f](https://github.com/sislelabs/kuso/commit/63d874f5b632143f55859fb6be5faff129c55d06))

### 🧹 Chores
- Chore: delete Vue legacy frontend; collapse dual-embed to single dist ([061f3c9](https://github.com/sislelabs/kuso/commit/061f3c945fab6e25681f4dc446eb2bd991d95a63))

## [0.2.0] — 2026-05-02

### Other
- Hack/install.sh: point at deploy/server-go.yaml + Go image ([8519234](https://github.com/sislelabs/kuso/commit/8519234d121fa34d83035e83a1c71e2e48486657))
- Cli: --yes flag on destructive deletes + --expires-at alias on token create ([d1bc685](https://github.com/sislelabs/kuso/commit/d1bc685f01aaac52c513201fd58c535fbfd74ea3))
- Rewrite: prismaTime adapter + admin bootstrap + Hetzner cutover ([0aef9a2](https://github.com/sislelabs/kuso/commit/0aef9a20836c12b43424c63b9fed7c4446ae5339))
- Rewrite: phases 18-22 admin tokens + audit + events + cleanup + SPA ([029f1fe](https://github.com/sislelabs/kuso/commit/029f1feaf7ef2abc877a5bee3f8ca85af8fa4b6e))
- Rewrite: phases 16-17 github admin endpoints + OAuth sign-in ([6a9b67b](https://github.com/sislelabs/kuso/commit/6a9b67bbc1043c01f1d460d2593afe0c71c43d99))
- Rewrite: phases 14-15 groups CRUD + notifications ([ee0a892](https://github.com/sislelabs/kuso/commit/ee0a8927431748ba5047bce223bc07b1f8d5944f))
- Rewrite: phases 11-13 addons + users CRUD + roles CRUD ([453c47f](https://github.com/sislelabs/kuso/commit/453c47feb30105d6a29c388dc81225598a5b1853))
- Rewrite: phase 9 config service + phase 10 status service ([3e4369e](https://github.com/sislelabs/kuso/commit/3e4369e4278cc1710835c16fe05e88fce1bc1ca5))
- Rewrite: phase 7 logs + phase 8 admin CRUD + container fixes ([5b87ded](https://github.com/sislelabs/kuso/commit/5b87ded5b89f4748395a4ec67e577d907606bcfe))
- Rewrite: phase 6 GitHub App + webhook (push/PR dispatch) ([3c050ad](https://github.com/sislelabs/kuso/commit/3c050ad9f20cd56a5cf39f636adf2355573bf406))
- Rewrite: phase 5 builds (KusoBuild lifecycle + status poller) ([de0e931](https://github.com/sislelabs/kuso/commit/de0e93175804578cb86a49c9837530f71b62211f))
- Rewrite: phase 4 secrets + secretsRev (race-free) ([df555aa](https://github.com/sislelabs/kuso/commit/df555aa12997ff3e4d0bd47c8c34d174153bf20c))
- Rewrite: phase 3 projects + services + env CRUD ([56f9355](https://github.com/sislelabs/kuso/commit/56f9355b7d5d54c8049683cce6fb1050e8882842))
- Rewrite: phase 2 db + auth (login + JWT) ([216da2a](https://github.com/sislelabs/kuso/commit/216da2a418c6a6b64dd46ae5b33e9a5f6014b52d))
- Rewrite: phase 1 kube client + typed CRD wrappers (#2) ([8df1708](https://github.com/sislelabs/kuso/commit/8df17085e943aaf75bf077fabaf7ea26479fdad5))
- Rewrite: phase 0 scaffold for Go server (server-go/) (#1) ([192156a](https://github.com/sislelabs/kuso/commit/192156ae6d9f46e0475b10b67af28ea0c31fdaee))
- Server(v0.2): preview env TTL cleanup reconciler (Phase 6) ([c7294d7](https://github.com/sislelabs/kuso/commit/c7294d7c72193e1ab3b2b6409b6b7f2b172002b0))
- Cli + mcp(v0.2): project/service/env/addon surface (Phase 5) ([ce60b93](https://github.com/sislelabs/kuso/commit/ce60b93dd62735a5686bcc189479b2f6e4288203))
- Client(v0.2): projects-first UI redesign (Phase 4) ([d7ad9dc](https://github.com/sislelabs/kuso/commit/d7ad9dca0bd0d5816bd6c77379c0eec1ebe9428f))
- Server(v0.2): GitHub App integration (Phase 3) ([1b37c58](https://github.com/sislelabs/kuso/commit/1b37c587991568fc9130db6c487eb3e4869d702b))
- Server(v0.2): add projects API surface (Phase 2) ([7dd3c64](https://github.com/sislelabs/kuso/commit/7dd3c6476a0312c63a2582ee2592e690b492543e))
- Operator(v0.2): replace pipelines/apps CRDs with projects/services/envs/addons ([5fa1e04](https://github.com/sislelabs/kuso/commit/5fa1e04cd43b6a2a850fe142ea3507f081579cd9))

### ✨ Features
- Feat: PATCH /api/projects, buildpacks+static runtimes, OAuth tests, backup, multi-tenancy ([350a8b5](https://github.com/sislelabs/kuso/commit/350a8b5ed2a3be0de30da4fef7e69e5a469665d0))
- Feat: nixpacks build strategy + correct kaniko paths + helm finalizer name ([f0bf401](https://github.com/sislelabs/kuso/commit/f0bf401c8e7e7d742c8c56860eb2ba2416b17e66))
- Feat(secrets): per-environment scoping with auto pod-roll on value changes ([6c594fa](https://github.com/sislelabs/kuso/commit/6c594fa31e32e3d3defbf0b2987ea2e616fc8ab0))
- Feat: install.sh polish + kuso token CRUD + kuso logs ([b966219](https://github.com/sislelabs/kuso/commit/b966219304b00942ed41b20b4c8f033341b3f7bd))
- Feat(cli,server): full e2e via CLI — project to running URL with secrets ([36c2621](https://github.com/sislelabs/kuso/commit/36c26213a9fe33d953439a748240de0e4aad4f67))
- Feat(builds,ui): kuso build pipeline end-to-end (Phase A) ([e7791e8](https://github.com/sislelabs/kuso/commit/e7791e88140fe796109bd217494f2b13d6f669f2))
- Feat: end-to-end install — Hetzner, ghcr images, hello-world deploy ([9524d3a](https://github.com/sislelabs/kuso/commit/9524d3a53f7a16b72b9d980b93c323948bab5193))
- Feat(cli): add agent-friendly 'kuso get' command tree ([fb5f42c](https://github.com/sislelabs/kuso/commit/fb5f42c3f9fe4d03f93f967513cf105e39c02022))
- Feat(mcp): add restart_app and tail_logs tools ([3f6a95d](https://github.com/sislelabs/kuso/commit/3f6a95d402299000e210243b42ae96aa7f438385))
- Feat(mcp): add list_apps, describe_app, troubleshoot_app ([b08430d](https://github.com/sislelabs/kuso/commit/b08430dccb0c0b16c1da1f374ef04a959864f536))
- Feat(mcp): scaffold kuso-mcp Go module ([3e10e7d](https://github.com/sislelabs/kuso/commit/3e10e7dc4e4e20d930a77e6742f02f61743c0df3))

### 🐛 Bug Fixes
- Fix(oauth): drop HttpOnly on JWT cookie; seed kuso-github-app from install.sh ([9d2c4a2](https://github.com/sislelabs/kuso/commit/9d2c4a229d41b4a1e0f266762f2e742bc4d1abc4))
- Fix: preview env survives PR sync + image gets promoted onto it ([f89eb33](https://github.com/sislelabs/kuso/commit/f89eb3311cd9d16d22be24bdc904ab279ab5e4da))
- Fix: build poller status patch + CLI env list/set/unset response shape ([f6a8fe7](https://github.com/sislelabs/kuso/commit/f6a8fe761237c9e29faafa089ca1541d21d173df))
- Fix(db): cascade Audit + Token + group + GithubUserLink rows on user delete ([44f7b59](https://github.com/sislelabs/kuso/commit/44f7b593ded3ce50ea2786c24b519c52136d5053))
- Fix(secrets): race-free single-key upsert/remove ([e307c77](https://github.com/sislelabs/kuso/commit/e307c77b2df69b1ee212e363e46b49a1a000a664))
- Fix(install.sh): create kuso namespace before applying registry ([73a24a5](https://github.com/sislelabs/kuso/commit/73a24a514b2e25276110e5c9b021e528cf323f1f))
- Fix(server,deploy): GitHub App install callback + secret wiring ([b770094](https://github.com/sislelabs/kuso/commit/b770094bec9a8b776e2b2cb50e9c03111f4686b2))
- Fix(addons,server): connection-secret naming + env merge-patch (Phase 7 smoke) ([f891ce4](https://github.com/sislelabs/kuso/commit/f891ce4af77e412e1b7668f47c6308533b163be8))
- Fix(server): three bugs in the first-boot config path ([a9bdc99](https://github.com/sislelabs/kuso/commit/a9bdc998061697508a00ab2b689ff0e5c7ae2676))
- Fix(client): blank UI on first load — four bugs in one chain ([82c4bd0](https://github.com/sislelabs/kuso/commit/82c4bd0dd043528beb197e907620c43c7ad02110))
- Fix: complete rebrand cleanup — kuso-dev -> sislelabs, add VERSION stubs ([494c1f6](https://github.com/sislelabs/kuso/commit/494c1f65a71fd8531a82c4d202b2cf87a590fd7a))

### 👷 CI
- Ci: add per-subproject GitHub Actions workflow ([0a801c2](https://github.com/sislelabs/kuso/commit/0a801c23a5a18fc6155af5fe1a88779eac69526d))

### 📝 Docs
- Docs: workflow reference + live test plan for Go server cutover ([0e1c727](https://github.com/sislelabs/kuso/commit/0e1c7270c230cc5e02ca30a473030eb9ccae6575))
- Docs: rewrite spec for NestJS → Go server port ([e0d139d](https://github.com/sislelabs/kuso/commit/e0d139d6dd1b0831cd78185f40801f12c4427046))
- Docs: v0.2 design — projects, not pipelines (Phase 0) ([cc10142](https://github.com/sislelabs/kuso/commit/cc101423f1ccb77989f0ea0df249fef49b253c9b))
- Docs: seed PRD, REBRAND notes, and .claude/skills ([94a2a18](https://github.com/sislelabs/kuso/commit/94a2a18fbafdabeae5cc6cd70364ed88704458cf))

### 🔨 Refactors
- Refactor: purge v0.1 modules — apps/pipelines/deployments/repo/addons (Phase C) ([b96a9b3](https://github.com/sislelabs/kuso/commit/b96a9b32fbf79d4bf30f00a31e5abd6e33f79220))
- Refactor: rewrite all upstream asset refs to sislelabs/kuso-* paths ([f552c51](https://github.com/sislelabs/kuso/commit/f552c51d5e44ee848cb2ee1069a52ce6c0a7bd8e))

### 🧪 Tests
- Test(operator): add CRD dry-run smoke test on kind (3b) ([07afaa0](https://github.com/sislelabs/kuso/commit/07afaa0f77518294f9c71b7a17d43550fdd9b5ab))
- Test(mcp): add stdio integration test suite (3a) ([631de55](https://github.com/sislelabs/kuso/commit/631de556e937237ed1647d3e0608c4cedff9205a))

### 🧹 Chores
- Chore: extend finalizer sweep to KusoBuild + bump server to v0.2.0-rc10 ([6fa4946](https://github.com/sislelabs/kuso/commit/6fa494611466c2378a2091847bf9c12c027b3818))
- Chore: close remaining gaps — finalizer sweep, runtime gate, dead CLI ([88505d4](https://github.com/sislelabs/kuso/commit/88505d4fd37d0d245451ad24248f200433ce1cb6))
- Chore(deploy): drop ghcr-pull secret — kuso-server-go is public on GHCR ([b9fcfa9](https://github.com/sislelabs/kuso/commit/b9fcfa94d64c92a452ba7c0e71177790fdf546f0))
- Chore(deploy): repoint manifests at GHCR Go image + add ghcr-pull doc ([0d06eb5](https://github.com/sislelabs/kuso/commit/0d06eb5d5479d3a14e7ed64f0c88181d8ca6055b))
- Chore: delete TS server, repoint helm chart + CI at server-go ([92221cd](https://github.com/sislelabs/kuso/commit/92221cde30c0ed8a9c12386809b254f1c7fdb6ed))
- Chore: bootstrap kuso monorepo ([0e7da66](https://github.com/sislelabs/kuso/commit/0e7da668102f7d76922077eb94e1a29ac7b8c617))

<!-- generated by git-cliff -->

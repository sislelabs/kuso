# Changelog archive

Older release entries split out of the main CHANGELOG.md once it grew past 50 releases. Promoted out of the main file release-by-release.

## [0.38.0] — 2026-11-09

### Other
- Create new addons on current majors ([a684b89](https://github.com/sislelabs/kuso/commit/a684b89636c1990d12e0da351f367d26b9e07b1f))

### 🐛 Bug Fixes
- Fix RabbitMQ crash-looping after a restart and Meilisearch never starting ([7e188c9](https://github.com/sislelabs/kuso/commit/7e188c9ae7e101ab53f972425bab8e77ffd48b91))

## [0.37.0] — 2026-11-08

### Other
- Pull the sandbox's Docker Hub images through mirror.gcr.io ([89aa324](https://github.com/sislelabs/kuso/commit/89aa324649e4cd1ef57d086667c818e001675388))
- Upgrade Prometheus to v3.16.0 ([4b3c31d](https://github.com/sislelabs/kuso/commit/4b3c31d980d314a018f750123372c55804e9ff68))
- Upgrade buildkit to v0.34.2 and the registry to 3.1.2 ([f70521b](https://github.com/sislelabs/kuso/commit/f70521ba96d26bb49cbb0cfdf0c0609304036452))
- Build new static services with node:22 ([c26b108](https://github.com/sislelabs/kuso/commit/c26b108616af47e5cf706bbb4d183f55be9e3870))
- Pull S3 addon images from pgsty/minio and pgsty/mc ([49fcd84](https://github.com/sislelabs/kuso/commit/49fcd84cde80305acd9ab7c830fcd2dfbeb33a07))

## [0.36.0] — 2026-11-08

### Other
- Keep addon images current: scan, pre-pull and roll newer builds of their tag ([7daec78](https://github.com/sislelabs/kuso/commit/7daec78f7a3aff990992bad9d8b9f06f415c9042))
- Let a second sandbox run beside another and pin its traefik chart ([11a8d43](https://github.com/sislelabs/kuso/commit/11a8d4392facdb08f5e4d397f27bbf7f922505f7))
- Delete orphaned registry repos by default ([f840349](https://github.com/sislelabs/kuso/commit/f8403496d45d20b268a996d9f7979d7aedde178d))
- Show the environment selector in the phone header ([c9ec4cb](https://github.com/sislelabs/kuso/commit/c9ec4cbe96ed5694e5d5ae7b891fa5b94c50348f))
- Say a reviewed source change deploys through its build ([567cb19](https://github.com/sislelabs/kuso/commit/567cb19f9a0b4ef2b9d84c6f9b1e27fd44369deb))
- Name a cordoned node and an early-closed build log stream ([dc19249](https://github.com/sislelabs/kuso/commit/dc192494b8d8849ddf3d94670660e7fa3bb45b5f))
- Match the Deploy settings to what pushes actually do ([7a91320](https://github.com/sislelabs/kuso/commit/7a9132097109375ea650030a403a7f473bc5c910))
- Count nginx [emerg], [alert] and [crit] lines as errors ([cca2838](https://github.com/sislelabs/kuso/commit/cca2838864f97215856256ea30c201ddfb6f1ed3))
- Stop "Applying changes" lingering after a rollout finishes ([7b71e03](https://github.com/sislelabs/kuso/commit/7b71e03e40a6e28eb6c12a5c9a90f28c4b648436))
- Flag builds that never became ready as rollback targets ([802e2fe](https://github.com/sislelabs/kuso/commit/802e2fe1c2000213e93bdd715e7d7a55bdab47da))
- Clear crash and alert notifications once they recover ([b8668ed](https://github.com/sislelabs/kuso/commit/b8668ed0ab3f84efed946da984fc0bfd55b3bddf))
- Block invalid ports and promise the real URL on image deploys ([d78e78e](https://github.com/sislelabs/kuso/commit/d78e78e097f37fc9973108619b9d94f953168440))
- Say why a build that can't start is stuck ([0759441](https://github.com/sislelabs/kuso/commit/07594415707b46fac5edd3d26454df207847b63a))
- Build when a reviewed change touches the service's source ([be5a5d4](https://github.com/sislelabs/kuso/commit/be5a5d43ffc95eb7f01e14406503c2cdf13e813c))
- Scope service history to the live service's lifetime ([323be42](https://github.com/sislelabs/kuso/commit/323be42952a39d08b7ce8f83560ba195dcb01488))
- Link failed-cron notifications to the service's full page ([1eed98e](https://github.com/sislelabs/kuso/commit/1eed98e732a32fda090b21b75b02454f4fa8c638))
- Point the Errors failure-state test at the panel's query ([a8b7e1d](https://github.com/sislelabs/kuso/commit/a8b7e1d527e042bbc43bf4fe0b0b2a929e2cb1af))
- Say how often an alert rule notifies and give Off its own shape ([6fd0532](https://github.com/sislelabs/kuso/commit/6fd05324ded43cae1716a415bf42bf920832e700))
- Open log lines from the keyboard, wrap by default and say Streaming ([2b645bb](https://github.com/sislelabs/kuso/commit/2b645bb2b5afeacfad142ee5162d5d40dd08cbf5))
- Name the metrics error card 5xx responses and draw sparse samples as stems ([f3ce183](https://github.com/sislelabs/kuso/commit/f3ce183e8015878757e0c2e01a68015bfe119a2e))
- Make Discord alert cards quiet and readable ([f9451ba](https://github.com/sislelabs/kuso/commit/f9451baedf803bbe6a4b3682ccd71db74d7db197))
- Link notifications to the service's full page ([52b9f96](https://github.com/sislelabs/kuso/commit/52b9f964b8db05436c19bf8162fab18a0ab18876))
- Count an alert's all-clear as recovery, not attention ([e6cf5d8](https://github.com/sislelabs/kuso/commit/e6cf5d8f8966ee0eb946a31a9fc4d2fdad1cc587))
- Say why the traffic charts are empty ([c7c44ea](https://github.com/sislelabs/kuso/commit/c7c44ea861dcc03ea15846988f9f68687709b3ec))
- Keep an error chain open until logship has stored all of it ([f56bb8e](https://github.com/sislelabs/kuso/commit/f56bb8e99deeba1942c83eaa2c7bda3c022b59ea))
- Land Change branch on the Branch field, focused and highlighted ([e422b22](https://github.com/sislelabs/kuso/commit/e422b223b7ed24e67848be4f5c0ff4d8abd3a2de))
- Put every marketplace icon on the same tile ([d9bfb15](https://github.com/sislelabs/kuso/commit/d9bfb1579493f86eddb045b55e5388d485988b2e))
- Give set-up teams a next-steps checklist on the welcome page ([849d8a0](https://github.com/sislelabs/kuso/commit/849d8a04ff1a98dba6b74064786205d084ab9d35))
- Lead settings with missing backup coverage and trim the long Cluster group ([f26e654](https://github.com/sislelabs/kuso/commit/f26e654e77ecaf86998446d9f08c0bd7fb839fd5))
- Log in to private registries and explain runtime limits in the image forms ([36af33c](https://github.com/sislelabs/kuso/commit/36af33c6db2e2eadc5f18c1951848e1aae76b6e6))
- Explain a rejected variable name on Enter and put the pooler note on its group ([39e2b25](https://github.com/sislelabs/kuso/commit/39e2b25c48fff27f178f4b51488db261609099be))
- Keep the focused field clear of the staged bar and announce its count ([cb5f5e2](https://github.com/sislelabs/kuso/commit/cb5f5e2a6ea4ffa8b306d6210011e4c9dac64a90))
- Say how each settings card commits and land search on the field ([ab88d1e](https://github.com/sislelabs/kuso/commit/ab88d1ec2798c6403240f2b302b7357594936278))
- Show Reverting in the health banner while a revert is in flight ([e097d2c](https://github.com/sislelabs/kuso/commit/e097d2cd7d3f82c1c97b7e035fefa702e546240d))
- Check the registry for an image tag before deploying it ([69a9682](https://github.com/sislelabs/kuso/commit/69a9682d467f65f4fc87e727aab69d9d808d4424))
- Lead a failing rollout with Revert and show why it crashes ([0daca2d](https://github.com/sislelabs/kuso/commit/0daca2d16e4e5009aee97de2310fec2579967f7c))
- State a build failure once and merge repeated pod events ([ac33696](https://github.com/sislelabs/kuso/commit/ac33696c48c4d2f0c05afc694989b1e53e4ed19f))
- Report why a service's container keeps crashing ([1ed4fa8](https://github.com/sislelabs/kuso/commit/1ed4fa8a753dd05be41c44881d7bbd54a2298fd4))
- Shorten the full-page toast for Settings and Logs ([b766241](https://github.com/sislelabs/kuso/commit/b766241cf8db6ac73f2678b1312dc70547176d63))
- Align the peek and full page and open Settings and Logs in the page ([56a16e3](https://github.com/sislelabs/kuso/commit/56a16e37d7c0501ba48fd615bd15d3ee62b1fbd1))
- Label uptime coverage as uptime ([081c8df](https://github.com/sislelabs/kuso/commit/081c8dfc506b819608b36a85279f5edc717e6dc9))
- List cron jobs in the resource rail and the phone project view ([c74f730](https://github.com/sislelabs/kuso/commit/c74f730b10ce0295738bf952112b01b6deda19b4))
- Make canvas cards say what they are and what failed ([3b5c9af](https://github.com/sislelabs/kuso/commit/3b5c9af9f226771efa4e90b839f341d7c7324685))
- Route canvas edges through their own ports and keep the opened node in view ([b2e168a](https://github.com/sislelabs/kuso/commit/b2e168aeaea6cd2d139bdafbf94ee7fb04727a72))
- Check status-chip text contrast and tint the locked delete button red ([b4c86fb](https://github.com/sislelabs/kuso/commit/b4c86fb3e0b76616d4bbe971b7a9d25e73f7f252))
- Show the missing GitHub App notice once per project ([39a09a6](https://github.com/sislelabs/kuso/commit/39a09a6bbf38a5a0276fa8dfe7394e8823b3e168))
- Tie settings copy to what the cluster and form actually do ([0e59b32](https://github.com/sislelabs/kuso/commit/0e59b321ef9dce7ead5e067def622719255a3f3a))
- Count staged changes the way the review lists them ([619f291](https://github.com/sislelabs/kuso/commit/619f291d9313020beeb1aeff7ed13aa91c0a3a1e))
- Ask which addons a new service connects to ([12e2055](https://github.com/sislelabs/kuso/commit/12e2055d86609b2f09da02b23b99cb94620b9a4e))
- Count failing services next to uptime coverage in the project strip ([201f901](https://github.com/sislelabs/kuso/commit/201f90115004dbb40aaafca733262e19eb44ec50))
- Follow rollouts in deploy feedback and lead failures with their fix ([a1a800a](https://github.com/sislelabs/kuso/commit/a1a800a8dd98c9a55372638015343bbb1f59abf1))
- Mark never-ran tags inside folded image switches ([911347a](https://github.com/sislelabs/kuso/commit/911347a05ff55be8d6db2a636858e6531c625b6f))
- Count every log line in one level bucket and offer Load older in history ([763f709](https://github.com/sislelabs/kuso/commit/763f709b79f1160bc31ed7f8abb89e35dc4efb08))
- Edit alert rules in place and send a test notification ([7ca7282](https://github.com/sislelabs/kuso/commit/7ca7282fa5a27c8d664e25c85d71c94197a7f7d7))
- Resolve error groups and filter errors since the current deploy ([321ec5b](https://github.com/sislelabs/kuso/commit/321ec5bcdeb1a08225142f4a1082113b3b5527b9))
- Locate the failure line in the shown build log and link to it ([e29fea7](https://github.com/sislelabs/kuso/commit/e29fea763f00c56e11fb8474dfce8193cc49ecd8))
- Roll back image releases in the viewed environment and mark never-ran tags ([88de777](https://github.com/sislelabs/kuso/commit/88de7774b7e493644b64c8b8874081265c676b78))
- Return only a delivery category from alert test sends ([117c935](https://github.com/sislelabs/kuso/commit/117c9359ba6337c0443ad54a2dc00ed1999eacae))
- Edit alert rules and send a test notification for one ([3f43643](https://github.com/sislelabs/kuso/commit/3f43643746e3ab42e7b3c041fa36afbf366c310a))
- Group nginx-style errors stably and let error groups be resolved ([54af656](https://github.com/sislelabs/kuso/commit/54af65662ed4c1ae9a8b99cda3cd6c2133ad5f63))
- Roll an image service back in one environment and record which images went live ([71e7028](https://github.com/sislelabs/kuso/commit/71e7028ec4d71defb75698c23ee09ce44686c6de))
- Match the fatal-error page's muted text to the new tertiary colour ([877ca14](https://github.com/sislelabs/kuso/commit/877ca140368088438009204ee080467fcfa58fba))
- Leave enough room for the addon status row and CVE chip ([2992779](https://github.com/sislelabs/kuso/commit/29927794e3807564d8dab4acbf22be243a8e4b74))
- Announce rollout state changes and make header actions one tab stop ([5bcbd83](https://github.com/sislelabs/kuso/commit/5bcbd8326ceae869e15212a7e5b8efa97ef6bdd7))
- Show a chevron on clipped tab strips and start phone logs unwrapped ([c6d0255](https://github.com/sislelabs/kuso/commit/c6d02557116f01518b31d77b58e91d208cd36e07))
- Shorten the errors-unavailable notice ([572e335](https://github.com/sislelabs/kuso/commit/572e335dfdf1d3b1cefc3ca64b2e5fbe9953271a))
- Widen addon cards for the CVE chip on the status row ([6e34337](https://github.com/sislelabs/kuso/commit/6e34337c3a31e37d1e1e707aeccf129ef338e2f0))
- Align full-page workspace content with the header grid ([1df44ea](https://github.com/sislelabs/kuso/commit/1df44ea5f194759f820d42bd35d31dce9aea5ee5))
- Say errors are unavailable once per page and summarise folded project groups ([522b7ca](https://github.com/sislelabs/kuso/commit/522b7ca37c6b1139c47a0a31968a6867a36952ea))
- Fit canvas card names and show a one-line cause on failing cards ([c89a05e](https://github.com/sislelabs/kuso/commit/c89a05ecb74fc936f979f1c45f63fa22be65d8d2))
- Raise tertiary text contrast for small meta text ([b6fd589](https://github.com/sislelabs/kuso/commit/b6fd589cbe087955e4550a8cdd56961b2d341a63))
- Drop the rollout_failing cause that repeated the server detail ([6ef694f](https://github.com/sislelabs/kuso/commit/6ef694f7a94f113506f1ba6d45419a1d00df795a))
- Say Not deployed for a never-deployed uptime check and flag missing error summaries ([08af1c1](https://github.com/sislelabs/kuso/commit/08af1c19c02e3be5796071bc18d95e4b0faa3012))
- Show failing rollouts with a revert, rollout outcomes on config changes and folded image flip-flops ([1811e58](https://github.com/sislelabs/kuso/commit/1811e58830a827a153d279533a682d3af1a35620))
- Derive every service status and count from one selector, including rollout_failing ([7506a4d](https://github.com/sislelabs/kuso/commit/7506a4dbc8d5b2cc7f51a0522da3ba5e7befa79e))
- Record which revision a revert replayed ([ab7f418](https://github.com/sislelabs/kuso/commit/ab7f41895a5776e5fecba57f578187cdc6529c7c))
- Ignore finished pods in drift and send each pod's image reference ([54d9ca0](https://github.com/sislelabs/kuso/commit/54d9ca01349a0709b02a63e319b3953a42863b0b))
- Call a failed build of a deleted service branch a failure with a fix, not a non-event ([77fbc74](https://github.com/sislelabs/kuso/commit/77fbc749695941a82f7da545abf0720f1f8b2d24))
- Report a rollout whose new pods fail while the old version serves as rollout_failing ([0040d64](https://github.com/sislelabs/kuso/commit/0040d64dad5160c9666827042b4032d14c8a05ee))
- Land newly created services and addon fix links on their full pages ([8a042a6](https://github.com/sislelabs/kuso/commit/8a042a690326ff162c6370667fd1a2de04d60d6e))
- Make the typed-name gated confirm button look locked, not broken ([530bb9b](https://github.com/sislelabs/kuso/commit/530bb9b221c4a78b33d5298ae8f195e1b0549b33))
- Count unlevelled log lines as other and give continuations their head's time ([11c427e](https://github.com/sislelabs/kuso/commit/11c427e92de52f399d996c9444cb5502347f3e0c))
- Show exact tab counts and scrollable tab chips on phones ([2ac3b06](https://github.com/sislelabs/kuso/commit/2ac3b06748339d9e859b9ee095c7369c638d0387))
- Land marketplace deploys on the canonical service page ([613adef](https://github.com/sislelabs/kuso/commit/613adef7781d3c1def1a0762bb754b59c90f95c0))
- Keep one remembered, resizable peek width across tabs ([0a8a469](https://github.com/sislelabs/kuso/commit/0a8a46932da0771b0510a6191441ea6865cc9e19))
- Read every service status from one selector and fold the problem banner into the health strip ([e54e46d](https://github.com/sislelabs/kuso/commit/e54e46d69453f719bf109f516ab4fa0eb47b78c9))
- Open the alert rule dialog in place from a service's Alerts card ([53980fe](https://github.com/sislelabs/kuso/commit/53980fe14ee2405610e7fe302583936c2ed0c5b6))
- Block adding a domain another ingress already serves ([dcedf44](https://github.com/sislelabs/kuso/commit/dcedf448a28760bd48852d9d8320730aa97eaa38))
- Grey out empty pooler keys in the reference picker and focus an inserted reference ([ad10e52](https://github.com/sislelabs/kuso/commit/ad10e5294c48e6578fff87450bcfa0122d1bd755))
- Keep the staged-changes bar off content and above the mobile nav ([80c23e8](https://github.com/sislelabs/kuso/commit/80c23e809bd3d7c70b94eb92d3fdfb157aaba0d2))
- Show the last health check test in the deploy review and confirm a failed one ([6f931f0](https://github.com/sislelabs/kuso/commit/6f931f018cd548cafbf334977349ef6415e350e8))
- Split pasted image references into repository and tag and require a tag ([cb72908](https://github.com/sislelabs/kuso/commit/cb729086bd4956d3fad397dd89505adce943a93a))
- Mount the staged-changes bar on the canvas and full pages and mark staged services on the canvas ([020cba2](https://github.com/sislelabs/kuso/commit/020cba25971afe13c7d3e7bba7658753fc6bd766))
- Underline active tabs in the accent and open notification targets as full pages ([6c42a64](https://github.com/sislelabs/kuso/commit/6c42a64f727f545908f588afbfc56be424afadc5))
- Show a not-found state for a service link that no longer resolves ([be5a71f](https://github.com/sislelabs/kuso/commit/be5a71fab387744beb50f438b84ece72bbe8c96a))
- Open the full page from the canvas, the palette and phones ([7a713c8](https://github.com/sislelabs/kuso/commit/7a713c83b8fae97727745672e4f854e0bfa602b0))
- Split the service and addon overlays into workspaces a peek or a page can host ([cf26f77](https://github.com/sislelabs/kuso/commit/cf26f773b00de22701808446c965e763fcb68961))
- Open sign-in on a canvas preview and carry the card recipe to projects and empty states ([f3c2089](https://github.com/sislelabs/kuso/commit/f3c20896daa89d2d9712b3f9c0225a5eb4e81e2b))
- Draw the canvas as drafting paper with lit node cards and a status rail ([9571bda](https://github.com/sislelabs/kuso/commit/9571bda25601497fc8031031c304c9de8270460f))
- Give kuso a display face, a sharper indigo accent and lit surfaces ([c323223](https://github.com/sislelabs/kuso/commit/c323223579a067d25baac05d80328cf9ba315517))
- Say deploying, not saving, in the settings card notes ([b220c9a](https://github.com/sislelabs/kuso/commit/b220c9a17a55ac17edbb3372e78b71542a2ad7b2))
- Settle the variables editor once a deploy lands and only mask secret-looking staged values ([b7a898c](https://github.com/sislelabs/kuso/commit/b7a898cba142c34af84642c77a4cb25b9a0bd531))
- Stage variable edits and deploy them with the settings ([2ce501b](https://github.com/sislelabs/kuso/commit/2ce501b683b2422995300ed0e9ae8c8693395bc3))
- Stage service settings edits instead of saving each card ([79eff4f](https://github.com/sislelabs/kuso/commit/79eff4f5d9502368d71c6e39f849d5ee52667fa0))
- Record the staged-changes note in the audit log ([4393c7d](https://github.com/sislelabs/kuso/commit/4393c7d572cd2c9f4facf71764b728fe93e2eb1c))
- Apply a service's staged changes as one env write so pods roll once ([9165af7](https://github.com/sislelabs/kuso/commit/9165af79e4dceafa00dba2ca33c8d7248d7d976d))
- Show what a settings change touched in deploy history and drop the unused trigger chip ([14b7120](https://github.com/sislelabs/kuso/commit/14b71201283c553ba03521877e7f6a86e7e916be))
- Show the auto-deploy pause even when the GitHub App is not set up ([32bc6bb](https://github.com/sislelabs/kuso/commit/32bc6bb42d3d25b3de695abab0c02f860c4f3609))
- Hide notifications for deleted services and add a project feed filter ([2080511](https://github.com/sislelabs/kuso/commit/2080511dc4b4248aa62a773ebd41eba894d65241))
- Rework the alert rule form and status dots ([739e2d8](https://github.com/sislelabs/kuso/commit/739e2d89958fb75010aa6807c652dcc9b52623e3))
- Offer Retry when a stored build log fails to load transiently ([af51b09](https://github.com/sislelabs/kuso/commit/af51b09c956c4a08c840232eca45ebd3c7c76fc4))
- Show build triggers as muted text and drop build time on rollbacks ([1afaa01](https://github.com/sislelabs/kuso/commit/1afaa01e4259dffc674fab16b81162eae28b97ae))
- Reclassify old generic build failures from their archived log ([f86cd40](https://github.com/sislelabs/kuso/commit/f86cd40c3872e158b753cd534db237233baab3c1))
- Give image services a release history with one-click rollback ([26025c7](https://github.com/sislelabs/kuso/commit/26025c717517b35806b99d11e93881994e50c2ce))
- Hold the overlay on Keep editing, size log tools for touch and make Stop copy honest everywhere ([aac7065](https://github.com/sislelabs/kuso/commit/aac7065a8c92a321b86e027883c374ebe1fbbd77))
- Tighten the never-deployed banner, widen Logs and Settings at 1440 and use the live URL on Deployments ([155e246](https://github.com/sislelabs/kuso/commit/155e2469528650858b5702bcdec8f71ecad9d739))
- Edit usage cost rates in a small form instead of the raw Kuso spec ([9c9ae5a](https://github.com/sislelabs/kuso/commit/9c9ae5a4aecd333dca0c25b1a48753bd3e940cb4))
- Lead the Backups page with coverage and overdue counts and point fixes at S3 first ([1aab4a1](https://github.com/sislelabs/kuso/commit/1aab4a18bd0253a5eae84797581a2b456f8933b6))
- Render addon-injected variables and addon references as the same chip ([76a5d60](https://github.com/sislelabs/kuso/commit/76a5d60fe94e4b2935756039a41bba18c366ecfb))
- Give phones a section picker and separate health tap targets, and fix overlay tab and scale input names ([6f0c7b8](https://github.com/sislelabs/kuso/commit/6f0c7b85c1a297b1cbb8c4a4f6e913d58f295159))
- Open the Errors tab on the overlay's environment with an All environments option ([90ff116](https://github.com/sislelabs/kuso/commit/90ff116049078204558b188f3154341740de0533))
- Drive never-deployed services from one first-run state and fit Stop and worker copy to ingress ([e0bf636](https://github.com/sislelabs/kuso/commit/e0bf636ea7109dcd960b01809893c19cb9f7c4b6))
- Call the uptime ping Uptime, keeping Health check for the pod probe ([b723cc0](https://github.com/sislelabs/kuso/commit/b723cc0f0baea13e088468c3f5c15e60eaf124d2))
- Say which environments each settings card and the variable list apply to ([5606adb](https://github.com/sislelabs/kuso/commit/5606adb0ec6d99c0d0a5aa89b291ad50c3646479))
- Guard every overlay exit with one unsaved-changes dialog and remember Expand per tab ([a767486](https://github.com/sislelabs/kuso/commit/a767486155fc644d3e76cd750d6ecf8f12463d35))
- Tighten the image form, template logos and mobile alert error copy after a look at 1440 and 390 ([ee6f389](https://github.com/sislelabs/kuso/commit/ee6f38939f2acc97c52f6a63436d1de58205a822))
- Treat container-prefixed kubelet notes as collector notes ([fbfc61c](https://github.com/sislelabs/kuso/commit/fbfc61ca0661b0e1f3ce7fa0f6c1102f6d9ce5c3))
- Name the timezone on cron schedules and custom log ranges ([fcfe653](https://github.com/sislelabs/kuso/commit/fcfe653d1e2bec9556b8f8fa779c368ceef35d1d))
- Collapse mobile recent alerts to a counted line with an error state and a server-side project filter ([e458ae3](https://github.com/sislelabs/kuso/commit/e458ae37a35597e74207d8b9768d5df3ddcd64bc))
- Order the log buffer by time, move collector notes to their own strip and drop duplicate timestamps ([424a066](https://github.com/sislelabs/kuso/commit/424a0667c17a939b0b0fc0b615c3fe872a2db180))
- Sort the project list view and mobile cards by status severity, then name ([4de89e0](https://github.com/sislelabs/kuso/commit/4de89e01068c1908b7e6c537e83ef8397c3cd0a2))
- Count failing and stuck services in the project headline, not just uptime checks ([20aa056](https://github.com/sislelabs/kuso/commit/20aa056a3d48a63fdc8693fea635b9898d6eefc3))
- Open projects and services from the palette on Enter, drill into actions with → or Tab ([d7c0051](https://github.com/sislelabs/kuso/commit/d7c0051d4b1ab38dc35a9c201c92dae40a6262dd))
- Show the same live URL on the canvas menu, palette and first-deploy checklist ([8fc1437](https://github.com/sislelabs/kuso/commit/8fc1437d317e3b6483d5871d2a64d5b6513230e2))
- Keep canvas service names whole: badges get their own row and cards widen for long names ([6ebc098](https://github.com/sislelabs/kuso/commit/6ebc09890295c7604b9241e7a0924f468fafa3af))
- Keep the stuck image-pull reason stable across kubelet retries and drop the redundant rollout chip ([16e20a8](https://github.com/sislelabs/kuso/commit/16e20a8c5ce38b95484df47b73c4be0021cbee02))
- Match the pod events section to the server's event shape ([8b263bf](https://github.com/sislelabs/kuso/commit/8b263bfac41448611aeb427667e0bfc96f242a0a))
- Count project card health with the Health page's buckets ([055901d](https://github.com/sislelabs/kuso/commit/055901dbf963f5a5bf453c860088eebfa37c2f3c))
- Read addon health from the server rollup in the addon overlay ([075f529](https://github.com/sislelabs/kuso/commit/075f52965d34cc12c6773d0528132e55fc50da13))
- Show Stuck with its reason in the overlay header and canvas card ([4613f2e](https://github.com/sislelabs/kuso/commit/4613f2ef32f5a230bc898aa786fdbb376323b73e))
- Count only current pods in instance and replica counts ([5a2c190](https://github.com/sislelabs/kuso/commit/5a2c1908576fa8a778802201d1f002e39686f6f9))
- Keep env state details from repeating the state ([0cada9c](https://github.com/sislelabs/kuso/commit/0cada9ca72a3d352974fcd2bbb592b9e1cf501c2))
- Read stuck and addon pod readiness from the server everywhere ([040f588](https://github.com/sislelabs/kuso/commit/040f588d02c01c9a4c7a58fd67cb5909de667f5a))
- Mark the kubelet's missing-container-logs line as a warning ([aecde7c](https://github.com/sislelabs/kuso/commit/aecde7cc0fc73728c8289b288a755ced0aca0161))
- Expose node pressure conditions in the node list ([823a8ac](https://github.com/sislelabs/kuso/commit/823a8acba6df8d52e42ad579deac4e3d03119822))
- Fold pod readiness into the addon list status ([5ca59a7](https://github.com/sislelabs/kuso/commit/5ca59a7154185c6e6509703c0dbdbbc9790a12a5))
- Report stuck rollouts, current pods and pod events for services ([5eadc70](https://github.com/sislelabs/kuso/commit/5eadc7099c4053062377041393572f163866c38a))
- Show the same live domain, version label and calm rollback chip across canvas and overlay ([24b3834](https://github.com/sislelabs/kuso/commit/24b3834127f7751b6d37da9812d4ae359351293f))
- Tidy the overlay on phones and colour Deploying like everywhere else ([486325d](https://github.com/sislelabs/kuso/commit/486325db891d8dd95c5e6f1237255e3890c2a70a))
- Stop repeating the failure cause and name addon versions one way ([151a4b8](https://github.com/sislelabs/kuso/commit/151a4b8c15040cb8c1087be4135213ab54610199))
- Show the exact DNS record to create when a custom domain is added ([0a2ec66](https://github.com/sislelabs/kuso/commit/0a2ec663d1138d1d41a23c4c2e14e686680c4cea))
- Flag env references an addon doesn't provide and offer the fix ([9ed4911](https://github.com/sislelabs/kuso/commit/9ed4911b0cc8b60fccda8f1e7cf39efe94eb98e3))
- List a service's alert rules in its settings and keep New alert scoped to it ([ad0ef88](https://github.com/sislelabs/kuso/commit/ad0ef88a2146e11fd1eecf796f58e2b435e23463))
- Show the service's pod events inline on Deployments ([328aa0b](https://github.com/sislelabs/kuso/commit/328aa0b0e95a738f6068d88aab37f00b5011110a))
- Show an image service's image and tag under Source and link the banner to them ([95bfed3](https://github.com/sislelabs/kuso/commit/95bfed3ee6cff68681b74fe57a4cce92786a503e))
- Make empty metrics one line and name sampling gaps instead of counting samples ([f5e7c0e](https://github.com/sislelabs/kuso/commit/f5e7c0e42f1aed9db63893e5d4081265da1537cc))
- Keep the service header steady and hide actions a fresh service can't take ([1d21824](https://github.com/sislelabs/kuso/commit/1d21824770960f08663fd601c38adc636dbdd82a))
- Title builds by commit subject and show rollbacks as neutral, pinned events ([afc6767](https://github.com/sislelabs/kuso/commit/afc6767d353e60797fb61e7c68b127263d5632bd))
- Mark date changes in logs, say in view on level chips, keep a compact clock on phones ([8b94067](https://github.com/sislelabs/kuso/commit/8b94067bba626fcef64a46dc747a53c487f34bc6))
- Collapse repeated mobile alerts and wrap their titles ([d2c7057](https://github.com/sislelabs/kuso/commit/d2c70575b38356397ca72e5ca9caf60c271754a2))
- Resolve a service's shown URL the same way on cards, canvas and list ([5bb9ac3](https://github.com/sislelabs/kuso/commit/5bb9ac33c2e85eab57d864818331f4e4aab737ad))
- Show node pressure on the nodes page and nav, dedupe roles and time out the package check ([1d1a5a7](https://github.com/sislelabs/kuso/commit/1d1a5a7901454e4e215d51d212fb5fbe7a290f8c))
- Link failing health checks in the canvas strip to their service ([027c20a](https://github.com/sislelabs/kuso/commit/027c20aa17346462d6782cda306682d7adb7fa36))
- Spell out project card status as live-of-total with the shared status colours ([b44fea8](https://github.com/sislelabs/kuso/commit/b44fea8f399c5ca5abcb909f0f82316a5e0e82c5))
- Teach the UI about live-build rollbacks, unreachable git hosts and disabled update checks ([7f19ded](https://github.com/sislelabs/kuso/commit/7f19dede6ce7704ddabfc79be2cb723fb0bc6b12))
- Give the canvas card's URL the full row ([d9d851e](https://github.com/sislelabs/kuso/commit/d9d851e9f25ac4f8ade99daa6005cfe941e440cc))
- Show the commit an env actually runs on the canvas ([55cfb32](https://github.com/sislelabs/kuso/commit/55cfb3252d50314dc51cb9b97cfd3ce5dd3d2954))
- Serve the running version even when update checks are off ([9a84b92](https://github.com/sislelabs/kuso/commit/9a84b9223f14db4586ff4dcc4c61e9cc96864e47))
- Show default alert thresholds and plain JSON for invites in the CLI ([e3f7c63](https://github.com/sislelabs/kuso/commit/e3f7c6310272d1e7cc6082e1c681d0ee8c603c88))
- Classify clone failures that can't reach the git host ([0185e08](https://github.com/sislelabs/kuso/commit/0185e08c1a1fb6fe4ceb5dd49eee007e53b8628b))
- Keep a service's branch in kuso apply when repo is omitted ([6e7953b](https://github.com/sislelabs/kuso/commit/6e7953bae6a33a6ce96044a6e16dfc1664a76fea))
- Group errors that differ only in ids, timestamps or durations ([abccc06](https://github.com/sislelabs/kuso/commit/abccc06adaef265356b2fc75e3d0f32ed8e24fbf))
- Stamp a deploy time on image-runtime services ([93f7108](https://github.com/sislelabs/kuso/commit/93f7108452a3df3594b33c91915d35b80a6623ca))
- Stop drift reporting a rollout or port change that never lands ([1a6e4fc](https://github.com/sislelabs/kuso/commit/1a6e4fc04a3ac5301b905438ae4c5f28445994ce))
- Roll fromService workers back with their source service ([bf4fdba](https://github.com/sislelabs/kuso/commit/bf4fdba78452e85b2834bca745333c5e622b7516))
- Render bell notifications through the shared humanizer ([ca0cb64](https://github.com/sislelabs/kuso/commit/ca0cb64af93bd026e32425bab2089882a858c4fe))
- Show Degraded in the service header when replicas are short ([c0ace33](https://github.com/sislelabs/kuso/commit/c0ace33cab88f0572dedfd4330099c108129dbfd))
- Show the new service's URL next to the create buttons ([4b35930](https://github.com/sislelabs/kuso/commit/4b35930da5496559571f92f31ea963091fd211d4))
- Let the service panel expand to full width and remember it ([848252f](https://github.com/sislelabs/kuso/commit/848252fecb2cf853e47ea5deb321ba3c10e82707))
- Scroll the shortcuts sheet on short windows and label panel shortcuts ([ddd0f3d](https://github.com/sislelabs/kuso/commit/ddd0f3d24a1a5af19bacde704ac03803d8d112fd))
- Match the service header status to the canvas and flag slow rollouts ([e72a4c7](https://github.com/sislelabs/kuso/commit/e72a4c7ad2436530695ecebac1947a55452e0012))
- Show the DNS record table whenever a custom domain's record is wrong ([9ea8f0a](https://github.com/sislelabs/kuso/commit/9ea8f0ae5dbb54953553ecb895fbd1bb42d2a31b))
- Pick the alert rule environment from the project's environments ([376f609](https://github.com/sislelabs/kuso/commit/376f6098f1f44007e39a8994067e62d4427edc1b))
- Title error groups without the log prefix and add Alert on this ([5d98bcb](https://github.com/sislelabs/kuso/commit/5d98bcb4e12327059c82c6f904562d1040d5d19f))
- Order the replayed log backlog by time and flag plain-text ERROR lines ([384a6d2](https://github.com/sislelabs/kuso/commit/384a6d2245eec599a1a3142868c288875b3009aa))
- Name the next step on failed first builds and block retries that can't succeed ([7366f84](https://github.com/sislelabs/kuso/commit/7366f84ebf272da93c2e38c21402943ac3f6706a))
- Use short service names in cron labels and raise sub-12px text to 12px ([2f7ecfb](https://github.com/sislelabs/kuso/commit/2f7ecfb6909463708aab352ad2a42377876411ea))
- Give every disabled save and action button a reason ([22f47be](https://github.com/sislelabs/kuso/commit/22f47bec1ac01b8cb56ada7352f7493642228d9c))
- Fold overflowing overlay tabs into More on phones too ([d58d01a](https://github.com/sislelabs/kuso/commit/d58d01a499ca21996c1cbc3e796318646a224fff))
- Name the failing channels in the delivery notice and label alert kinds ([fb9cb83](https://github.com/sislelabs/kuso/commit/fb9cb83e267422c33274baecc8e8eecf614fb51f))
- Show audit entries as human actions with resolved user names ([a90d930](https://github.com/sislelabs/kuso/commit/a90d930a198c1fe5eed5b0eb8bde7bc32cdc9fd4))
- Stack health strip values under a dotted label and grey out paused checks ([19e7cee](https://github.com/sislelabs/kuso/commit/19e7ceea30f8ee9354a86d4a71fc007bd1a46721))
- Keep the notification glyph regex lint-clean ([b1b3ce0](https://github.com/sislelabs/kuso/commit/b1b3ce06ac21203860091f4f6e22c38f242aeb33))
- Fit the canvas to its content, show edge toggle state and open the list on narrow screens ([53a5b03](https://github.com/sislelabs/kuso/commit/53a5b035fba3a1ff76d1b0250bffa3783d847e8f))
- Let health strip values wrap, fit the list view at 768 and name the env in Metrics ([dacaa6d](https://github.com/sislelabs/kuso/commit/dacaa6ded9e1c76330e496113471ee458d65e6fb))
- Humanize notification text in the mobile incident view ([2bbf5af](https://github.com/sislelabs/kuso/commit/2bbf5af7ad75b3b8752d2bbeb010f58232681dea))
- Count only signed-in users as active and show the viewer as active now ([1b758f2](https://github.com/sislelabs/kuso/commit/1b758f2227784245c72b6880b94ac08f3a9be12d))
- Show a project's auto domain while its custom domain isn't serving ([944939e](https://github.com/sislelabs/kuso/commit/944939eeb17e1021adb958cd0b7d978f29cf57d6))
- Read uptime, replica counts and errors one way, scoped to the viewed env ([6ec2075](https://github.com/sislelabs/kuso/commit/6ec20757f4a010f32febb666d192a489ee291a07))
- Format CPU one way across cards, canvas, metrics, usage and nodes ([1c4dfd9](https://github.com/sislelabs/kuso/commit/1c4dfd9a99173ef4ef5786ee66a41beba9e2124c))
- Mount the service health strip and show the addon's running version ([073907a](https://github.com/sislelabs/kuso/commit/073907a1a2ea7d64f105fe5454f9ddee4d56b3cf))
- Underline the marketplace updates link so it reads as a link in light mode ([9f49c84](https://github.com/sislelabs/kuso/commit/9f49c848e2f76bce2bccbd7a08fc6c6698c52cb0))
- Align detected-settings labels with and without a provenance marker ([c92dc43](https://github.com/sislelabs/kuso/commit/c92dc43d21aa1680184570de702c4652a6001f02))
- Put the repo owner filter beside the search and shorten ages on mobile ([29bf4f8](https://github.com/sislelabs/kuso/commit/29bf4f8b00c6eaf87c68d97113630e5d1a6dd6c7))
- Point admins at updates when the marketplace catalog is small ([193f436](https://github.com/sislelabs/kuso/commit/193f436fc6e46654d3986de1b6193f57edb7f90c))
- Open the welcome stepper on the first step not yet done ([7b76c74](https://github.com/sislelabs/kuso/commit/7b76c74b13f82dce0bbe9c1fab7ef2178dac3589))
- Stop claiming kuso read the repo when detection failed ([ae9e763](https://github.com/sislelabs/kuso/commit/ae9e763e320935a700b122b3a2c91d7f83b11eb2))
- Sort the repo picker by last push with an owner filter ([b02854a](https://github.com/sislelabs/kuso/commit/b02854ac3551d5bec641cc11934bb95efe090926))
- Return GitHub repos most recently pushed first with their push time ([3bd5855](https://github.com/sislelabs/kuso/commit/3bd585526cab7a510099b453ae000a012c05f2ad))
- Restrict .env.example import to project editors ([1635de7](https://github.com/sislelabs/kuso/commit/1635de74afe265938a277bbb6a458418e811ccee))
- Import .env.example keys and label secret and empty addon rows ([c78ff4b](https://github.com/sislelabs/kuso/commit/c78ff4b50d04ddd84d92491a5ab77ae838e65fa4))
- Mark the Domains card as applying changes immediately ([3707440](https://github.com/sislelabs/kuso/commit/3707440b0fac475e4736123d2b1ff853f87cfa86))
- Serve a service repo's .env.example keys for import ([6a1d18f](https://github.com/sislelabs/kuso/commit/6a1d18f7198a031f995f3d7997ad91594a31379e))
- Name the keys a secret change touched in revision history ([01e89db](https://github.com/sislelabs/kuso/commit/01e89dbc917c4155c2f914935b4022789c9fdc9e))
- Open alert rules to project editors with project and service pickers ([9729420](https://github.com/sislelabs/kuso/commit/97294202fb715078ebb0c17e93b843d9e7da495e))
- Let project editors manage their project's alert rules ([153576f](https://github.com/sislelabs/kuso/commit/153576f385fcaab415c0c065a4078572ea732ae3))
- Expose an addon's running version from the pods response ([9d36822](https://github.com/sislelabs/kuso/commit/9d36822ebebbc2ac68eb26961816c165668545c1))
- Report the running image and version of an addon's datastore pod ([d07835e](https://github.com/sislelabs/kuso/commit/d07835e7935c767e0547158067a5d7dca62d7f68))
- List Alert rules for project members and stop promising marketplace apps the catalog may lack ([fa51f52](https://github.com/sislelabs/kuso/commit/fa51f52973217916d46b9a8b86c75c15ba0efe8d))
- Show a green dot for no failing backups with the coverage gap as an amber caveat ([157e496](https://github.com/sislelabs/kuso/commit/157e4965b720d4bf35a43cec7f7ec046e2ebd48b))
- Keep canvas badges on one row and read deploy age, domain and stats from project facts ([a338aa5](https://github.com/sislelabs/kuso/commit/a338aa510634ee49f54d29832568da6bd18fd74d))
- Name addons like services in the overlay and offer the fix next to a blocked Back up now ([342d603](https://github.com/sislelabs/kuso/commit/342d603bb27b123bb480e3c1c49b33d0fe0a397d))
- Explain every disabled action and keep Save disabled until something changes ([23ae1a2](https://github.com/sislelabs/kuso/commit/23ae1a28c9aacd20a285782dc46640e5f3684944))
- Show scroll fades on mobile overlay tabs, pin the newest Rollback, honour reduced motion in scripted scrolls ([e47c903](https://github.com/sislelabs/kuso/commit/e47c903ca70d94c500146dbaa84840e728903791))
- Return focus to the canvas node or list row that opened an overlay ([951108f](https://github.com/sislelabs/kuso/commit/951108f0f08fa33694568ca86d369541041fc7b6))
- Keep popover focus rings unclipped and dim the canvas less behind overlays ([dc8199f](https://github.com/sislelabs/kuso/commit/dc8199fece109c6f14c22b97962a2f580b0c37db))
- Mark bell notifications read only when opened or on Mark all read ([2ee6573](https://github.com/sislelabs/kuso/commit/2ee657369a81842ba1f03a9ef25ed5ca4361d9f9))
- Use the scrim token for the cron dialog backdrop ([51bd549](https://github.com/sislelabs/kuso/commit/51bd549e9daa2e820386bc4903ed0a7ea33c6b8d))
- Pick the project's headline domain by base domain, apex and service name ([9166cf1](https://github.com/sislelabs/kuso/commit/9166cf1f1b32cd78abe90c3e64718df86094a946))
- Render every activity actor the same way and expand long messages in place ([f49aefd](https://github.com/sislelabs/kuso/commit/f49aefd29987e900697ed993445067c984006afd))
- Count addon backups against one denominator and state the usage page's scope ([3728972](https://github.com/sislelabs/kuso/commit/37289724ecc2cfa10ef2381b71224f43c84793de))
- Show last seen, an Invited state and only live invites as pending on the users page ([9e40fa4](https://github.com/sislelabs/kuso/commit/9e40fa4e5acfec1a9e22219e1264e81342ef2ca7))
- Word missing-endpoint notices from the server's answer, not a version guess ([42e05bf](https://github.com/sislelabs/kuso/commit/42e05bf7d2f9168b5819c89d57c3452900570781))
- Show replayed log backlog without fabricated times and relate error-line counts to error groups ([3a124d3](https://github.com/sislelabs/kuso/commit/3a124d3bd756484273e1664c913c2b84bd9c6610))
- Store the user id, not the username, on terminal and port-forward audit rows ([f3aab88](https://github.com/sislelabs/kuso/commit/f3aab88aba3e8b499b5f4075419f4e6c31bc9f6c))
- Record last sign-in for OAuth and invite logins and bump it on authenticated requests ([f839a0f](https://github.com/sislelabs/kuso/commit/f839a0f609a1cf5e4bef8a8b1feda510aacdc15f))
- Group multi-line errors into one occurrence and hide old split groups ([0058f2f](https://github.com/sislelabs/kuso/commit/0058f2f27d809a5ca2416a880b64da3f2685a8b4))
- Describe marketplace deploy failures instead of showing the raw error ([494edb2](https://github.com/sislelabs/kuso/commit/494edb2ddfdae98662322026157005aff374cc39))
- Gofmt Go files touched by the UI uplift ([793e0cd](https://github.com/sislelabs/kuso/commit/793e0cd02d5dd28a024ee273d33e65d7d5923e91))
- Keep the healthcheck blast radius and patch type in the shared modules ([367a7e3](https://github.com/sislelabs/kuso/commit/367a7e341c0aaacd8d23e48e1534676485520f76))
- Route raw error toasts through toastError ([f99f725](https://github.com/sislelabs/kuso/commit/f99f725869667541a1d9952e93d9fee4d1296dcb))
- Return GitHub's real status from detect-runtime ([0818bc2](https://github.com/sislelabs/kuso/commit/0818bc2f173f0e5bcc61b44eaf2f94b576d2b32b))
- Explain repo URL read failures instead of showing the raw fetch error ([f7c9120](https://github.com/sislelabs/kuso/commit/f7c912026619f3c03285ebfc3f5b33eca619b9c6))
- Read every error badge from the shared project error summary ([98252a5](https://github.com/sislelabs/kuso/commit/98252a5aaea70218a531927f7b5aefac89e13629))
- Offer a Skip to canvas link on the project canvas ([09a1d29](https://github.com/sislelabs/kuso/commit/09a1d291d8720e22ec784432661838db3e5ed7ba))
- Rank a service named like the query above variables and actions ([0250dd7](https://github.com/sislelabs/kuso/commit/0250dd7f4bbed660f1a4b00feb8ae931a9281d40))
- Use one chevron on new-project option cards and tighten marketplace cards ([a5e8334](https://github.com/sislelabs/kuso/commit/a5e8334a8628789cfe764d06fcb1e37341f6465d))
- Track a project's first URL and tune the page for narrow screens ([5bd9f74](https://github.com/sislelabs/kuso/commit/5bd9f74166497954962af87ac7f5e5a6efecc109))
- Make the canvas one keyboard stop with tidy routed edges ([64eade1](https://github.com/sislelabs/kuso/commit/64eade1216770b51f5912b782c55734883bbe10d))
- Give every marketplace app a real logo and flag unsafe first runs ([cf359b1](https://github.com/sislelabs/kuso/commit/cf359b1b5bb5acca3e175cb0d5e09db6db2b9985))
- Explain why repo detection failed and never strand the user ([ef78740](https://github.com/sislelabs/kuso/commit/ef78740425663fe84722eb75cf8534e696e09aea))
- Rank the palette by current project, recents and stars ([694753c](https://github.com/sislelabs/kuso/commit/694753c2556c21182165c456e9f942fa19e12ffc))
- Badge the Errors tab with the shared 24h error count ([d304322](https://github.com/sislelabs/kuso/commit/d30432254e3c51ecc231ec5234e0c90c0005e9ff))
- Stop storing log lines twice after a leader change ([ffac14c](https://github.com/sislelabs/kuso/commit/ffac14cb7d5f69d4d1a1348df96fb5f5df2b93f6))
- Leave deleted services out of the project error summary ([b3efba3](https://github.com/sislelabs/kuso/commit/b3efba30949f69464fbe47d558b51ae979f5f3d7))
- Show the app health rollup at the top of the Health page ([09b824c](https://github.com/sislelabs/kuso/commit/09b824c04de61cd8862c145648d43d40dbcbed9d))
- State sample counts on sparse metrics and explain live-only resources ([556f539](https://github.com/sislelabs/kuso/commit/556f53996de12abc1fddd6880965f95f21219fd8))
- Leave a gap in live resource samples while no replica reports ([2025195](https://github.com/sislelabs/kuso/commit/2025195ee41bfd28313c929dda618f1056713220))
- Draw sparse metric series as dots instead of filled spikes ([afcec6c](https://github.com/sislelabs/kuso/commit/afcec6c592f20bde7e95512c11da719fce3ab6ec))
- Give errors one definition and label the deep link with its time ([781be0c](https://github.com/sislelabs/kuso/commit/781be0c582e652b64c4f1d11472542a851f334f7))
- Show absolute arrival times and label level counts as lines ([5e83473](https://github.com/sislelabs/kuso/commit/5e834733d75e0ac6c93a984e9a03366f0c3b9fe2))
- Count only runtime output as a service's errors ([01f7b0b](https://github.com/sislelabs/kuso/commit/01f7b0b78c1253a448714a092fafc7cd6e3fc9a6))
- Describe confirm dialogs and their typed-name input with the consequences text ([66c49f2](https://github.com/sislelabs/kuso/commit/66c49f2fbad1593a98bd51acee07bb5c648bbafa))
- Make deploy history scannable: quiet actions, failure inline, config rail ([5883f3e](https://github.com/sislelabs/kuso/commit/5883f3e265732e4a910f340a01c77d1915174de6))
- Derive a failed build's step and a newer failed release from build data ([6478874](https://github.com/sislelabs/kuso/commit/647887419a4330c6925dabbb7876a64cc196afc7))
- Keep one Back up now and the same backups summary across the addon overlay ([c0783ce](https://github.com/sislelabs/kuso/commit/c0783ce540b1ec1aaef7fc9d8b9eeecc389aed19))
- Diagnose stuck certificates in the Domains card ([e8b22ac](https://github.com/sislelabs/kuso/commit/e8b22ac04fdb7fce034590a48a723b2b8fc36b51))
- Let an explicit domain re-check skip the status cache ([982976e](https://github.com/sislelabs/kuso/commit/982976e6d5869f5224d52ef1b3ed2247cbdf69ba))
- Explain why a domain's certificate isn't serving in domain status ([10905ff](https://github.com/sislelabs/kuso/commit/10905ff6993c27604e7cc8add38492e341e7cdcb))
- Settle in-overlay jumps to a settings card once cards above it load ([5152288](https://github.com/sislelabs/kuso/commit/51522883ddf0ebb106a7798828944adebc5a9585))
- Show Shell on desktop and let overlay tabs scroll sideways on phones ([b902c63](https://github.com/sislelabs/kuso/commit/b902c63b30d9b44677feec969eec9970c4fa2c5e))
- Keep the open service or addon overlay and its tab in the URL ([fa80c44](https://github.com/sislelabs/kuso/commit/fa80c446377860b70851162670fe922a18d14e06))
- Accept health check edits on service PATCH ([e5ce7f6](https://github.com/sislelabs/kuso/commit/e5ce7f693a85adee6000fa182550fefbfc449d9e))
- Let the addon overlay report tab changes so the page can mirror them in the URL ([c32098e](https://github.com/sislelabs/kuso/commit/c32098e8d331b666e23eabde0213d6f1d9e94a14))
- Tighten usage and backups status copy ([c36a23f](https://github.com/sislelabs/kuso/commit/c36a23f26585b6c81cabb5bd3e6df613e80548b9))
- Align users table headers with their columns ([544a45d](https://github.com/sislelabs/kuso/commit/544a45dbfc3ce45c37722ecc8c585c8401e67fa2))
- Use switches for on/off settings across settings pages ([a2ec495](https://github.com/sislelabs/kuso/commit/a2ec4955459c9cef272ca6c517e9527ed12492f4))
- Support several skip links with a useSkipTarget registry ([c9c4738](https://github.com/sislelabs/kuso/commit/c9c47380092bcdfa9b404b267cf93a2158a071f5))
- Draw one focus ring on every focusable element ([83ca320](https://github.com/sislelabs/kuso/commit/83ca320698ff4e0d044bfe89beb8bb1f0d503f30))
- Give the light-mode primary button a saturated green so it reads as primary ([3e8ed7c](https://github.com/sislelabs/kuso/commit/3e8ed7c90f4fe16fa674275bcb7808276e16944d))
- Make the usage page count match the projects page and speak plainly ([fd75dd8](https://github.com/sislelabs/kuso/commit/fd75dd8d82d0b49d4dbd1e9898748a896a733730))
- Tag usage rows as project, platform or deleted ([d8f5697](https://github.com/sislelabs/kuso/commit/d8f5697d75fa90547544e939da9e64484d11339f))
- Turn the settings landing page into a status board and collapse sidebar groups ([9fa6ddc](https://github.com/sislelabs/kuso/commit/9fa6ddc785d19e06873974cb96a79cc507f86ab8))
- Use a switch for alert rules and accept prefilled create links ([02e31e2](https://github.com/sislelabs/kuso/commit/02e31e2a508f5436e5b973a211a0a9d4f4642648))
- Confirm role changes on the users page and order the actions column ([56666e4](https://github.com/sislelabs/kuso/commit/56666e452706352ac2fee7ac9dc22e81d2f7f43d))
- Default the bell to what needs attention and keep successes out of the badge ([8bde660](https://github.com/sislelabs/kuso/commit/8bde660514f22f5ad24ecaa0567191f437ddf933))
- Let the notification feed and unread count filter to events needing attention ([f12a361](https://github.com/sislelabs/kuso/commit/f12a3617aaa0b7b4e885385102ff1cdeb02cad82))
- Close the Gitea installer and Vaultwarden open sign-up ([8f47be5](https://github.com/sislelabs/kuso/commit/8f47be5526c36ecf4c7e169ae9b6ae73aca3a81a))
- Pre-seed admins and close public sign-up in marketplace apps ([c623639](https://github.com/sislelabs/kuso/commit/c623639be2590a73404d938177cbe441e200ee94))
- Drop marketplace apps that open setup to the first visitor ([35031e8](https://github.com/sislelabs/kuso/commit/35031e88a74532101750158ccda37666e1c89131))
- Render every marketplace template in the catalog test ([e564927](https://github.com/sislelabs/kuso/commit/e5649277d1f179967f8aece3f33203d88d8b53e4))
- Move Stop and Restart into an overflow on mobile incident cards ([3e1ba60](https://github.com/sislelabs/kuso/commit/3e1ba60ebbfef858c715fbbee0d996f5d1a05f7e))
- Stack the projects toolbar below 1024px so filters don't run under Sort ([5106837](https://github.com/sislelabs/kuso/commit/51068379c0a3f70d16079059eadc36cf259b5222))
- Use the shared status vocabulary for canvas and list labels ([716c350](https://github.com/sislelabs/kuso/commit/716c350239b17f1d348d7c1b57243672dae1ac56))
- Let the add-service form return to the detected-settings summary ([f604a84](https://github.com/sislelabs/kuso/commit/f604a8436291c56f7d7577d13b8730bbd7091f7e))
- Give owned pages the shared header with title-matching breadcrumbs ([25ff303](https://github.com/sislelabs/kuso/commit/25ff3030aa35942e53ce0226977081443773bf00))
- Lead add-service with a deploy-now card of detected settings ([5fddca6](https://github.com/sislelabs/kuso/commit/5fddca6c35400bfd5d47bb443c8e43f63ed39e58))
- Wrap canvas node badges under the name instead of truncating it ([a75d515](https://github.com/sislelabs/kuso/commit/a75d515d44df816f1f528480289b3ea66a0a6d77))
- Restyle project settings as cards with a save per card ([b9b1444](https://github.com/sislelabs/kuso/commit/b9b14446b2a112720ff782324185a140d5d43fbf))
- Show 24h log errors on project cards apart from Failing status ([109716a](https://github.com/sislelabs/kuso/commit/109716aa8ca0e20d451947cbd6e0a60c736f54b1))
- Keep project view in the URL and calm canvas edges until hovered ([8ccb02a](https://github.com/sislelabs/kuso/commit/8ccb02a8335d77adafc078837fdf8f0f2cff0438))
- Offer service actions and settings pages from anywhere in the palette ([025cac3](https://github.com/sislelabs/kuso/commit/025cac359adce9f2b42847ec859fdb498544c449))
- Give production-affecting confirms one caution style and calm the pending-change chips ([8e8d8ad](https://github.com/sislelabs/kuso/commit/8e8d8ad108b85ab5d277c2a6acc9f76a688d4d7c))
- Use the shared service status words in the status pills ([4af8a93](https://github.com/sislelabs/kuso/commit/4af8a9391a77b6812fc06091b45f896ed1b76e76))
- Call a sleeping deployment Sleeping, matching the status vocabulary ([63c814d](https://github.com/sislelabs/kuso/commit/63c814db82f56b7c165dbe6031e119e9c7466272))
- Open logs from a metrics chart click in the service overlay ([557143f](https://github.com/sislelabs/kuso/commit/557143f4e2b3b70a2f802f87214b5800deff9c7c))
- Give the dark primary button more colour so it doesn't read as disabled ([8b7f09d](https://github.com/sislelabs/kuso/commit/8b7f09d93eef5b94dfadb16600ee4c89e67e586b))
- Put Redeploy beside Restart and Stop in the header and walk the first deploy to live ([1a0e9f6](https://github.com/sislelabs/kuso/commit/1a0e9f6e9b46ca70c6eb73f38217770462e6ae04))
- Name kuso's build containers and reuse the row title in the rollback dialog ([fc99d90](https://github.com/sislelabs/kuso/commit/fc99d90554aa5e0ad298cd7c45da0bf9c1f5a8c2))
- Show the first error on failed builds, rebuild pruned commits, explain rollbacks ([1624737](https://github.com/sislelabs/kuso/commit/16247379f89b481d09552502e010b301c13d6fc6))
- Fold build logs into BuildKit steps and land on the failing step ([8b4f824](https://github.com/sislelabs/kuso/commit/8b4f824a9fbec999ca92e8373d8cbb836c5a27e8))
- Keep 2000 lines of each archived build log, capped at 384 KiB ([a688d01](https://github.com/sislelabs/kuso/commit/a688d01951a17e22fe8c227342a4dc1004ef285e))
- Preview stack frames and the introducing build on error rows ([f57e9f9](https://github.com/sislelabs/kuso/commit/f57e9f9b4eb9cdcce195f00f56bd55049b51d022))
- Lay out metrics as one traffic row with a shared crosshair ([3170a1d](https://github.com/sislelabs/kuso/commit/3170a1df7a450996536848cf0983921d0acff801))
- Show arrival age for untimed live lines and tidy logs on phones ([ff0cb82](https://github.com/sislelabs/kuso/commit/ff0cb82f4cff6d83216eda71e46596a5a79b2105))
- Mark live log lines that arrive without a real timestamp ([d7ce2bd](https://github.com/sislelabs/kuso/commit/d7ce2bd57c7caa735ed2e8aabea5284715ce236c))
- Match feed title glyphs with an alternation instead of a character class ([d1398ef](https://github.com/sislelabs/kuso/commit/d1398efb1593729572c096a0106a3e741f789c42))
- Use a neutral unread badge and drop status glyphs from feed titles ([cdf39f5](https://github.com/sislelabs/kuso/commit/cdf39f5b6c18ad91b5a5551c1b570ec52cf6c76b))
- Keep secrets masked on older servers and sentence-case the data grid ([b58d8c4](https://github.com/sislelabs/kuso/commit/b58d8c45a3158f6a9b3cd48b03d27cf2b2067e4f))
- Make each project card grid a single tab stop with arrow-key movement ([be79918](https://github.com/sislelabs/kuso/commit/be7991818d6a3ee9c3eab89999d932bdc0ff1065))
- Fold repeated audit rows and render reads in a neutral colour ([36dee71](https://github.com/sislelabs/kuso/commit/36dee71ceba106ba49079d5fcd7cf59d0b5d4b7b))
- Use the run vocabulary for backup coverage and a distinct Health icon ([c0cda22](https://github.com/sislelabs/kuso/commit/c0cda224084107d68ecf31b960e7b1c871909d48))
- Move shortcuts and theme into the account menu and label nodes at md ([4067dc5](https://github.com/sislelabs/kuso/commit/4067dc517949fa8237dfd6850b6368d8de0008ad))
- Give the addon overlay the service overlay's chrome ([f5130a4](https://github.com/sislelabs/kuso/commit/f5130a4f4fd19e41822557a816ce1fcdc13c113b))
- Serve masked addon connection info without an audit row ([cd0fc7d](https://github.com/sislelabs/kuso/commit/cd0fc7d4c40e127c8cb8bd1374441eb65800112b))
- Type pod failure fields and only claim registered shortcut announcements ([5ec6d17](https://github.com/sislelabs/kuso/commit/5ec6d17ccc5befb8ef63f56edf6e6e4dd1edc3bb))
- Offer Deploy on never-built services and tidy create forms ([2c4c7ed](https://github.com/sislelabs/kuso/commit/2c4c7ed210b6cd144bdd94c27ae0e8c67616cabf))
- Tidy the image rollout card and the deploy target toggle ([a8c3889](https://github.com/sislelabs/kuso/commit/a8c3889e92dc785fb1b987174cd3b20003a26240))
- Hand canvas shortcuts to the global help and recolour addon edges ([fcbbe21](https://github.com/sislelabs/kuso/commit/fcbbe21f26e61ad817c5bfa8e6e7da5c2fccfc77))
- Lay out a fresh canvas the same way on every load ([e69c642](https://github.com/sislelabs/kuso/commit/e69c6428d09a64d2c8268642aabd1716634fa0e9))
- Seed the Metrics panel's CPU and memory charts from server history ([15bf267](https://github.com/sislelabs/kuso/commit/15bf267469c275cf9dad721b55878c92dc12e5fc))
- Keep 24h of per-service CPU and memory history in memory ([4e6f344](https://github.com/sislelabs/kuso/commit/4e6f34479e1c0a59510e04b5c74067ad1c62dce4))
- Ask before switching overlay tabs with unsaved edits ([5b55bce](https://github.com/sislelabs/kuso/commit/5b55bcecab8c2e9d75125f775d0c619b24fc2657))
- Preselect the project when opening the marketplace from one ([d18d4e7](https://github.com/sislelabs/kuso/commit/d18d4e72ca51be6fae7fdef9d7320a4409baaed1))
- Show the rollout on Deployments for prebuilt-image services ([f78c64b](https://github.com/sislelabs/kuso/commit/f78c64b3c17c939acc9fd78b5d0f7b01113688a6))
- Report why a service pod isn't ready yet ([925bf69](https://github.com/sislelabs/kuso/commit/925bf6901606bc1fd5ec148810a966a21d5507f7))
- Badge canvas errors from one project summary request ([df611d5](https://github.com/sislelabs/kuso/commit/df611d52d2f8e5b1e9de3103c448fe5706dd95da))
- Offer create without deploying on add-service and new-project ([729514a](https://github.com/sislelabs/kuso/commit/729514a6b0359fa77f546353fbe24e3ca7fd828e))
- Let service create skip the first build ([f1c949d](https://github.com/sislelabs/kuso/commit/f1c949dd6fad239c20d68effeeac40b3b038222c))
- Use the shared page header on project settings ([5eb0249](https://github.com/sislelabs/kuso/commit/5eb0249b9bce7afba3bf18217eecaf445f9450a9))
- Size the addon Fixed tag to the label scale ([a6e917d](https://github.com/sislelabs/kuso/commit/a6e917dbe98db73701578fcf93e57574983c9d83))
- Give small buttons and copy buttons a 40px touch target on coarse pointers ([4032451](https://github.com/sislelabs/kuso/commit/40324518326f3b1b0d6121db3cb439079c87fce6))
- Require the token name to revoke an API token ([df257a1](https://github.com/sislelabs/kuso/commit/df257a12020c1abb1c24fe4b726042acc348ab7f))
- Use the shared Button for welcome links, the deploy coachmark and the cell editor ([a5a544f](https://github.com/sislelabs/kuso/commit/a5a544f8bfd4e4431d9a2777469551bcb67d3a9e))
- Use status tokens instead of raw palette colours ([b6cf898](https://github.com/sislelabs/kuso/commit/b6cf898435289c7da79d1c5e5d4bb257ada5f22f))
- Replace native selects with the shared Select ([1b22056](https://github.com/sislelabs/kuso/commit/1b22056864eea29f15d44c37bba5e8f3e9e83e70))
- Scroll long ConfirmDialog bodies inside the panel and tidy the uptime badge ([8250de5](https://github.com/sislelabs/kuso/commit/8250de5765b87c069f6f19d8d5c4bda349a19fcf))
- Move tiny tracked-out labels to the 12px sans type scale ([615414d](https://github.com/sislelabs/kuso/commit/615414d1fce85913684761aac4c489fb7098a24e))
- Rework node cards into a capacity dashboard ([c73a585](https://github.com/sislelabs/kuso/commit/c73a5853f62c960e36075e84098a24682120b1e4))
- Adopt shared Switch, Segmented, CopyButton, TimeRangePicker and PageHeader ([c5f5fbd](https://github.com/sislelabs/kuso/commit/c5f5fbd6235508e6a8040372aa5dbff50faf3ba8))
- List panel and palette keys in the shortcuts help, claim the canvas handoff ([9e66934](https://github.com/sislelabs/kuso/commit/9e66934f368220ed3507c890569905ef0de9a8c0))
- List exactly what a service delete removes and keeps ([1dd7c9a](https://github.com/sislelabs/kuso/commit/1dd7c9a4b7edb44b12182c791dc0b31c4b7ef543))
- Redesign service settings as per-section cards with domain status ([f0c62b9](https://github.com/sislelabs/kuso/commit/f0c62b9dbf4c065513a18089778ed3d6de10cf0a))
- Rework env vars editor with raw .env mode, references and save review ([fa8ecd9](https://github.com/sislelabs/kuso/commit/fa8ecd99c33ae986b44ddd0fbc834b9668b941db))
- Adopt the shared settings header and width on remaining pages ([9bec1de](https://github.com/sislelabs/kuso/commit/9bec1ded298b33d3e4c8d96d1ed828d78fa119d6))
- Adopt settings primitives on integration pages and resolve muted-by users ([b64660b](https://github.com/sislelabs/kuso/commit/b64660beef5c02de160a2632960dca1aa8934598))
- Adopt settings page and section primitives on account and cluster pages ([0e109f4](https://github.com/sislelabs/kuso/commit/0e109f44784d3c9fc26f63973c7925f9e45efd3e))
- Show the health success state once ([af2523d](https://github.com/sislelabs/kuso/commit/af2523db8024ea4f3115dbdd1c5d0a1f8a6bcc64))
- Render release notes as Markdown on the updates page ([4752d0f](https://github.com/sislelabs/kuso/commit/4752d0f5199c4e7b9dab7bcea1010b164a3a5405))
- Show usernames and avatars in the audit log instead of user ids ([f5712fc](https://github.com/sislelabs/kuso/commit/f5712fc2de1fe8665e39d21761674ac58c3e2f8a))
- Rebuild the users page as a responsive table with resolved invite authors ([0e35d28](https://github.com/sislelabs/kuso/commit/0e35d283da0e34d00cbf45d38b6693aadf08d9a7))
- Move cluster config onto settings sections with stacked fields ([d02deae](https://github.com/sislelabs/kuso/commit/d02deae8afa159cdf0f6e8ae33fcdb89ba12a691))
- Resolve user ids to usernames via a shared user directory hook ([5622e64](https://github.com/sislelabs/kuso/commit/5622e64dae45b70abe69708e4ea1ea341481561f))
- Rework canvas nodes, badges, legend, shortcuts and layout reset ([17d3970](https://github.com/sislelabs/kuso/commit/17d397074b9c0959c43311f88feafbe8446d42db))
- Derive one status per service, addon and cron node ([71a7678](https://github.com/sislelabs/kuso/commit/71a7678aa5419bfdc15b2c1de0effbebfbc118ff))
- Redesign marketplace and deploy dialog around an explicit project choice ([8be2ee7](https://github.com/sislelabs/kuso/commit/8be2ee7ac08a8168e9f1a09558817e64d46e0393))
- Polish welcome guide typography ([7f46ac0](https://github.com/sislelabs/kuso/commit/7f46ac0e5dd4ddc220fc1432f482603d8d08c1b7))
- Rework projects list: search, status filter, one health status per card ([45da336](https://github.com/sislelabs/kuso/commit/45da336de1da6aaf59b6e4a9f65c26efa0916c18))
- Lead the new-project page with importing a Git repository ([47ca3fb](https://github.com/sislelabs/kuso/commit/47ca3fbedc9249f193dcb0cda4fe8ce4653d53e0))
- Restructure add-service into source, configure, variables and deploy steps ([d5360be](https://github.com/sislelabs/kuso/commit/d5360be653fc3945b47c50988700b2c0105f578d))
- Rebuild the command palette as a global, nested index ([3ff78a4](https://github.com/sislelabs/kuso/commit/3ff78a48eb1c0fefe02af9f3cee65067068b7800))
- Tidy the Kubernetes events table and uptime badge ([161cd8c](https://github.com/sislelabs/kuso/commit/161cd8c8d09d73ffaec0ee147c78512a43868251))
- Show stack traces, history and events in the Errors tab ([e0d1682](https://github.com/sislelabs/kuso/commit/e0d1682a8e8322d5e32dbdd2429539ad4f59cc52))
- Chart service metrics as time series with deploy markers ([ede5018](https://github.com/sislelabs/kuso/commit/ede501802e9118ca7730fcdb1e927935e369660d))
- Rebuild the logs view as one live-plus-history viewer ([0843900](https://github.com/sislelabs/kuso/commit/084390059cb07a948dc306f63666a59b0ffe76e9))
- Stamp live log frames with kubelet timestamps ([0080c89](https://github.com/sislelabs/kuso/commit/0080c89b4b4a0c7f84e001437d27750d20017717))
- Make overlay tabs accessible ARIA tabs with overflow and g-chords ([6a3d0b8](https://github.com/sislelabs/kuso/commit/6a3d0b82b306fb36bb6e23053f2beeedaa9f8e4e))
- Redesign the deployments tab around a single live deployment card ([5141aa5](https://github.com/sislelabs/kuso/commit/5141aa5bc8e0b482ab4e658f0c02fdb1d8e40004))
- Raise overlay text to the 12px floor and use semantic colour tokens ([c252cf5](https://github.com/sislelabs/kuso/commit/c252cf55b41ffafcf375685fd7c858c58c39968f))
- Show a Settings crumb on the settings root and fit the range picker to its content ([35acab2](https://github.com/sislelabs/kuso/commit/35acab2f408b4e5b412e2bea362a6659306fca7b))
- Polish sign-in, 404, error and awaiting-access pages ([1ae8562](https://github.com/sislelabs/kuso/commit/1ae8562b8212e4e9ee460f73f808e68bcb5976b6))
- Make the global chrome responsive and keyboard-first ([b343f6f](https://github.com/sislelabs/kuso/commit/b343f6fac7ce1058991642efeaaf7781fbfbf004))
- Rebuild theme tokens for AA contrast and one accent hue ([a98a312](https://github.com/sislelabs/kuso/commit/a98a312659022608a8405a874b48c33a0a241d5a))

### ✨ Features
- Add a Resolved view, Undo and a Recurred marker to the Errors tab ([eaa89c3](https://github.com/sislelabs/kuso/commit/eaa89c3e8f3ad10f3e2c1076a915925f9edf9a55))
- Add groupTitle that masks per-occurrence ids ([7c785e9](https://github.com/sislelabs/kuso/commit/7c785e9d0e5cd5b280ef14aaa66df74f97624d56))
- Add an endpoint that lists a service repo's branches ([54cfb73](https://github.com/sislelabs/kuso/commit/54cfb7336e3a96946353af15fd0077e111751d35))
- Add one StatusChip for error, CVE, rolled-back, pinned and staged markers ([ed505fe](https://github.com/sislelabs/kuso/commit/ed505fea98e0db1c85c7e02713f81314671523b0))
- Add a rollout_failing alert kind ([60b78be](https://github.com/sislelabs/kuso/commit/60b78be1ed74a03424616961ad6f40de4855fde2))
- Add compact canvas density, grade the error chip and darken the light addon edge ([3629157](https://github.com/sislelabs/kuso/commit/3629157070417bfcf10795947132479fc34c8b82))
- Add a Deploy image action for image services ([55345ad](https://github.com/sislelabs/kuso/commit/55345ad27f752435a840ee752e5934549c36e64e))
- Add full-page service and addon views with a resource rail ([fb59f08](https://github.com/sislelabs/kuso/commit/fb59f08df5ce47dc8d6b648e5bc295614eae7932))
- Add the staged-changes store, review dialog and deploy bar ([6b573ea](https://github.com/sislelabs/kuso/commit/6b573ea0ebf2cb464511dcd86837cad1ba1fde1b))
- Add crashloop, deploy_failed and healthcheck_failing alert kinds ([3f50b8f](https://github.com/sislelabs/kuso/commit/3f50b8fed98618b8e9129d3378a3eabd39d04a70))
- Add a per-service switch that pauses push deploys ([28a88b4](https://github.com/sislelabs/kuso/commit/28a88b436e48b19199fd324b8c2da8886a128943))
- Add a field-by-field diff renderer for settings revisions ([90742a2](https://github.com/sislelabs/kuso/commit/90742a29c2ea443fba3df5ef8cdfd4649240d6d6))
- Add a Deploy a container image path to the new-project page and show template logos ([a1480be](https://github.com/sislelabs/kuso/commit/a1480bed0d938567af81512b16c4964c69a2ea0a))
- Add a classifier that explains why a pod isn't running ([e3d11b4](https://github.com/sislelabs/kuso/commit/e3d11b4049be0538e46854b8ea3eb30e076cc1a2))
- Add a confirmed roll-back-to-previous-build action to the command palette ([3b91b2a](https://github.com/sislelabs/kuso/commit/3b91b2a0a8cdf487872a42b532db931e0cda770a))
- Add a settings finder and show the deployed branch as the field value ([756885a](https://github.com/sislelabs/kuso/commit/756885a8b6d35435488b700d8e973a1eb49f4ff8))
- Add a sandbox seed with realistic review data ([2102245](https://github.com/sislelabs/kuso/commit/210224561bda243f2465db427188edc87a67f8b1))
- Add a Test path button to the health-check settings ([1b6d223](https://github.com/sislelabs/kuso/commit/1b6d223f6a88a26f4726ef770fe11ae414e16d52))
- Add a health-check test endpoint that probes one of the service's own pods ([6b00784](https://github.com/sislelabs/kuso/commit/6b007841f69a7e2e3d994a56091f3eff6c9f8fd9))
- Add a service health strip for the overlay header ([0c08235](https://github.com/sislelabs/kuso/commit/0c0823501c791bac459a5070863fa62cf93ce103))
- Add shared project facts: deploy age, primary domain and stats label ([6e7dda3](https://github.com/sislelabs/kuso/commit/6e7dda33c094973b5e78acba5b88921c229e7018))
- Add an app-level health rollup model across all projects ([5a8fc2a](https://github.com/sislelabs/kuso/commit/5a8fc2a4a64db551dee400ae9b4b31eaa1e50825))
- Add one shared rule and wording for addon backups ([37043d2](https://github.com/sislelabs/kuso/commit/37043d2c8273c7b50c8cf1d682b320c209d0b3cb))
- Add prefilled alert-rule shortcuts to the service header menu ([621dfc9](https://github.com/sislelabs/kuso/commit/621dfc9a223a35c83408f4e6e2fc55247a388cc1))
- Add a health check card to service settings ([a27d7a0](https://github.com/sislelabs/kuso/commit/a27d7a0bde63a94fe8ba66104202b85c590c6d8e))
- Add describeError and toastError for human error messages ([4bbcb21](https://github.com/sislelabs/kuso/commit/4bbcb21cb26af8ba34b6ad7bdd2f0c726cb16cb4))
- Add five more no-signup apps to the marketplace ([11839c6](https://github.com/sislelabs/kuso/commit/11839c655a797ec9e695f47d15a337d98f626d56))
- Add Healthchecks and browser-only tools to the marketplace ([bd5f99f](https://github.com/sislelabs/kuso/commit/bd5f99fffd86ff6b2110bc1d4ad37f17ad492742))
- Add AI and media apps to the marketplace ([c0e2e23](https://github.com/sislelabs/kuso/commit/c0e2e237cd5a50b09358136ebeceb845f2960fb8))
- Add developer and data tools to the marketplace ([6ffcb05](https://github.com/sislelabs/kuso/commit/6ffcb05767f1fc736f983ae410de7306c36d8467))
- Add productivity apps to the marketplace ([a88405b](https://github.com/sislelabs/kuso/commit/a88405ba012c7ccb41d2ea711a0b78482657d1e9))
- Add comms, monitoring and analytics apps to the marketplace ([de71eb1](https://github.com/sislelabs/kuso/commit/de71eb13bf0b88f36e730b4082111f200a13a571))
- Add CMS and wiki apps to the marketplace ([b5fa18d](https://github.com/sislelabs/kuso/commit/b5fa18dd1c80127f783bf98275fe6797fab99abc))
- Add content, productivity, media and ai marketplace categories ([71cc8ef](https://github.com/sislelabs/kuso/commit/71cc8ef0217f816a0d1ef3a995582a5b192249aa))
- Add Mark all read and an unread filter to the notification feed ([42a6fee](https://github.com/sislelabs/kuso/commit/42a6feedf7d5004b84d00847857917daae078a3a))
- Add on-demand backup runs and stored-backup downloads ([99598e9](https://github.com/sislelabs/kuso/commit/99598e9003d5d9d6e6f22ee842456d307a93ebbb))
- Add a severity-scaled Callout and stop using warning for info ([e6e1f68](https://github.com/sislelabs/kuso/commit/e6e1f68a10a80f0eac597948d74aec4915ae5aaa))
- Add one status vocabulary and use it in the service overlay header ([7a275c1](https://github.com/sislelabs/kuso/commit/7a275c19d4eff39f833a38a4d6bb2d13bdb3114e))
- Add a project-wide error summary endpoint ([3ff2315](https://github.com/sislelabs/kuso/commit/3ff2315844898343edb347c704081707ae91b5a3))
- Add per-env domain DNS and TLS status endpoint ([75e1ae6](https://github.com/sislelabs/kuso/commit/75e1ae66d69f6732875a58ba91b17982d1b0e49d))
- Add raw .env parser, save diff, secret heuristic and ref autocomplete logic ([3def2ad](https://github.com/sislelabs/kuso/commit/3def2adb0b541f4186434ef89593148d28626d43))
- Add a safe Markdown renderer for release notes ([802f141](https://github.com/sislelabs/kuso/commit/802f141292e6fe27b2af1166057de1438f903170))
- Add settings sidebar layout and shared page/section primitives ([c867486](https://github.com/sislelabs/kuso/commit/c86748670c9a07f334423fc9a5b2cdd6481410dd))
- Add project list view, guided empty state and not-found page ([139457b](https://github.com/sislelabs/kuso/commit/139457b9ecc7a5106e1815cfe528981ceb8f0e9b))
- Add .env parser and shared create-service body and flow helpers ([45ff5d4](https://github.com/sislelabs/kuso/commit/45ff5d44c9dc34b172e45d1b4a00712b4897ce28))
- Add log search forward cursor and error group detail endpoint ([d80a898](https://github.com/sislelabs/kuso/commit/d80a898a852bb17480def2a2dc9acd9e5e4c8e28))
- Add addon health strip and clearer connection and vuln summaries ([67deb4f](https://github.com/sislelabs/kuso/commit/67deb4f4a7bacb5062971f581644f4625a9c1ee1))
- Add PageHeader, PageContainer, TimeRangePicker and ErrorState ([49e6da6](https://github.com/sislelabs/kuso/commit/49e6da6e52bd54fb29bc5706eec418cbe9328a83))
- Add design-system primitives and a single primary button style ([c6ae687](https://github.com/sislelabs/kuso/commit/c6ae6877e5198081ba001d0ebbf10f54b24bd1fa))

### 🐛 Bug Fixes
- Fix fallthrough lint in the status mapping ([9a62554](https://github.com/sislelabs/kuso/commit/9a62554d6985cb7d4952487013bc8a2bc3905bd4))
- Fix mobile overflow and remaining mono prose; tidy addon settings and SQL tab ([37f7052](https://github.com/sislelabs/kuso/commit/37f70528f2d87b4f472dd82ff01a67f175693a0d))

### 🧹 Chores
- Remove unused canvas vuln badge component and helper ([08f590d](https://github.com/sislelabs/kuso/commit/08f590dfb2a6cf961abc7a4158f5d1c24d9cc3c9))

## [0.35.0] — 2026-11-07

### Other
- Reuse the image of an identical sibling build instead of rebuilding ([d365c15](https://github.com/sislelabs/kuso/commit/d365c15e9d87e0e1c03891cd6c395f4f1b580987))

## [0.34.2] — 2026-11-07

### Other
- Show the top consumers of a node's CPU, RAM and disk ([472038c](https://github.com/sislelabs/kuso/commit/472038cd14c3522b0fe0441aeac93b12bb3a88b4))

## [0.34.1] — 2026-11-07

### Other
- Lengthen the operator's periodic resync for projects, services, envs and crons ([c655b2f](https://github.com/sislelabs/kuso/commit/c655b2f50d300b03cb8d24fb7a93527ec9ac6ece))
- Read node disk usage from the kubelet stats endpoint ([5844cb0](https://github.com/sislelabs/kuso/commit/5844cb0a67a90a1d4fcc49032f95e8c55c865816))

## [0.34.0] — 2026-11-07

### Other
- Default vulnerability scanning to report mode ([3e68e62](https://github.com/sislelabs/kuso/commit/3e68e62557a885217876e4b8b83e05de6bc12084))
- Keep staging env-groups from reaching production ([5f8b48f](https://github.com/sislelabs/kuso/commit/5f8b48f0072422357fbc1a469bee74c57ca6eadc))
- List only the project's pods for the project vulns endpoint ([78b815f](https://github.com/sislelabs/kuso/commit/78b815f462b75f51855db5c393e1c800f168fda1))
- Scan externally pushed images with the build's push credentials ([35a1469](https://github.com/sislelabs/kuso/commit/35a146951c9367cbc5c99f1c2d45aa2ddf06fdea))
- Run the vuln gate before the same-repo sibling hold ([ad04146](https://github.com/sislelabs/kuso/commit/ad0414645dd7f37920f2bdda5d206429711506ee))
- Keep the vuln gate clock when the since annotation is lost ([77b6f6f](https://github.com/sislelabs/kuso/commit/77b6f6fa9b016fdec47b4b732b8d105eeb081b70))
- Fail the vuln gate open fast when the scanner is broken ([bb23862](https://github.com/sislelabs/kuso/commit/bb238626d297ed9bfc7cbb45e7673e950f5a5dde))
- Baseline the first vulnerability sweep instead of alerting per owner ([00e4f7a](https://github.com/sislelabs/kuso/commit/00e4f7a3c79745b385fe5784cbb8b5ff917a4ce3))
- Prune gone vuln inventory and its notified records ([153032c](https://github.com/sislelabs/kuso/commit/153032c6cb21df142003cf89d1ba59c84b580204))
- Keep the last succeeded vuln scan when pruning ([31570e1](https://github.com/sislelabs/kuso/commit/31570e1c7ae04ca0c2b582090d060bdd2cac4f89))
- Enforce one running vuln scan with a partial unique index ([db60b2b](https://github.com/sislelabs/kuso/commit/db60b2bebc64b4db97716026e3d315fdc09e498a))
- Promote immediately in report mode and explain vuln-blocked builds ([2dd8e20](https://github.com/sislelabs/kuso/commit/2dd8e20cc30ae50435308201ad0bc63e97b6351d))
- Badge canvas nodes whose live image has fixable critical CVEs ([7f7a7f9](https://github.com/sislelabs/kuso/commit/7f7a7f95c1b7f7f0d5b9e0788275f57a95469f86))
- Document vulnerability scanning in the kuso skill ([45845f1](https://github.com/sislelabs/kuso/commit/45845f1e294802738df8e8ea30d930bd29c9a407))
- Fail a scan whose Job stays unreadable past the runtime cap ([f4cac04](https://github.com/sislelabs/kuso/commit/f4cac042ad576392bf6a3d0860ba121288d838cc))
- Purge vulnerability policy, ignores and inventory with their project ([55a62fd](https://github.com/sislelabs/kuso/commit/55a62fdd66f6b9836ad37663158bc4b8cf0685c6))
- Declare the security event types beside the other build events ([460bf3b](https://github.com/sislelabs/kuso/commit/460bf3b5c2c254c71dbbd9c163c6b553037771bd))
- Gate build promotion on the vulnerability scan verdict ([0fef558](https://github.com/sislelabs/kuso/commit/0fef558bfb25586471241dabaa841aad9f4c435e))
- Grant kuso-server pods/eviction for PDB-aware node drains (LOOP-14) ([b4f24f8](https://github.com/sislelabs/kuso/commit/b4f24f894caa19dfce26ad7fcbebca1e1a84a03b))

### ✨ Features
- Feat(marketplace): add obsidian-livesync template ([b3950b0](https://github.com/sislelabs/kuso/commit/b3950b0512b8e21fa2d693f7272fa762a71f82af))
- Add admin Vulnerability scanning settings page ([9f0f68d](https://github.com/sislelabs/kuso/commit/9f0f68d9fdab33c36cef8c39927fb054aeb223bd))
- Add Vulnerabilities tab to the service and addon overlays ([2f80c48](https://github.com/sislelabs/kuso/commit/2f80c48aa5a700cd0f998adad97d9669bd015067))
- Add vulns feature module with contract types, hooks and filter logic ([3a9df3c](https://github.com/sislelabs/kuso/commit/3a9df3ca4cb2c862c43117e65f8d3b43f7f68b5a))
- Add read-only get_vulnerabilities MCP tool ([b40cba3](https://github.com/sislelabs/kuso/commit/b40cba35cfd362371b328d2592eec80ec175c280))
- Add kuso vulns command group ([626b945](https://github.com/sislelabs/kuso/commit/626b94518372feeebcca7f5a09462fd648913a58))
- Add vulnerability-scanning API client to the CLI ([e13c3ce](https://github.com/sislelabs/kuso/commit/e13c3ce22d932820f9b45fd2164bc855731bc62d))
- Add vulnerability HTTP API, admin settings and router wiring ([aa5ddc4](https://github.com/sislelabs/kuso/commit/aa5ddc49dcf0a0a166ad1136fc5f7492b57ac6ac))
- Add vulnscan inventory, nightly sweep and security notifications ([20c09e6](https://github.com/sislelabs/kuso/commit/20c09e625f850c60ea8a56f31d0bd36472671d3b))
- Add Trivy scan worker, report parsing and gate verdict logic ([d5de18f](https://github.com/sislelabs/kuso/commit/d5de18f7dcacf8b918f165c83f6cd01a0ba79170))
- Add vulnscan migration and Postgres repository ([dcb5157](https://github.com/sislelabs/kuso/commit/dcb51578e2226e6c21e81285c0dde141be7fdfe5))
- Add vulnerability scanning spec ([873f389](https://github.com/sislelabs/kuso/commit/873f3896d020f1eb33459c09b0a96d0bac7ee8e1))

### 🐛 Bug Fixes
- Fix(marketplace): render a prompt's default when it is left unanswered ([b178116](https://github.com/sislelabs/kuso/commit/b17811632490b5b482ef5e8b26313af37fe42a3f))

### 📝 Docs
- Docs(kuso-yml): command replaces the image ENTRYPOINT, not CMD ([40333ad](https://github.com/sislelabs/kuso/commit/40333ad1520d0a4aebadd8468b44e7fbaf595d6c))

## [0.33.0] — 2026-11-04

### Other
- Pin the service-name length budget at create with a test (BUILD-06) ([c3cd212](https://github.com/sislelabs/kuso/commit/c3cd212c4df3b232c416bf4b4c7744aeb146e402))
- Expose unresolved compose vars in the import preview response (CLI-11/12) ([0c66d9f](https://github.com/sislelabs/kuso/commit/0c66d9fbf24f80e140e79fba3f9beaab03e33481))
- Page run logs with sinceTime so kuso run -f is lossless (CLI-06) ([f18ebc3](https://github.com/sislelabs/kuso/commit/f18ebc3ce1f0a49d4e5767df748c610219bc3a9b))
- Give web-imported Coolify services unique slugs and check repo on 409 (CLI-01) ([456665f](https://github.com/sislelabs/kuso/commit/456665fa15f857827eedebe4ad1d479d0e81772b))
- Return [] instead of null columns from the SQL runner (WEB-17) ([07c4be2](https://github.com/sislelabs/kuso/commit/07c4be2ad59fd27cff72e3df72ed75970dc72ca0))
- Store incident PR links only for https://github.com/ URLs (WEB-22) ([3a82c5d](https://github.com/sislelabs/kuso/commit/3a82c5da96e9c3ca3b6ef53382701f1e70ea316e))
- Reject a masked drain header value under a new name (WEB-18) ([e212cea](https://github.com/sislelabs/kuso/commit/e212cea1889805abf8c0f3ef6f526dfd66d3b99d))
- Require typed confirmation for sibling-addon restores (WEB-03) ([fc7c415](https://github.com/sislelabs/kuso/commit/fc7c41549d88a7c619988c730caa592f5677ec0a))
- Refresh CRD schema goldens for widened cron secretRef and addon passwordSecret doc ([f48f9d6](https://github.com/sislelabs/kuso/commit/f48f9d66e2b837e43f41cb3e8dd833a75043636d))
- Keep the full redpanda tag as the addon version in compose import (CLI-22) ([ee59491](https://github.com/sislelabs/kuso/commit/ee59491e8b0e5e2f35a54c764b37febc7bfc664c))
- Document the real MCP confirm contract and compose apply gates (CLI-24) ([f8107b7](https://github.com/sislelabs/kuso/commit/f8107b705bf46a2d3b7ef96656beb941f720ec2a))
- Send the localhost vhost Host header on WebSocket dials (CLI-16) ([b0bda81](https://github.com/sislelabs/kuso/commit/b0bda811a91d31674511dd5210747dc0c4182349))
- Make MCP manage_addon delete take the typed name from the caller (CLI-04) ([6fee88e](https://github.com/sislelabs/kuso/commit/6fee88edf689e21d86de7970473c95fc92a40361))
- Decode kuso.yml with yaml.v3 for the MCP apply prune gate (CLI-03) ([eca0e4a](https://github.com/sislelabs/kuso/commit/eca0e4a563a5f8dff55b2162a1cf3d15d0946eac))
- Write spec export and compose import files owner-only (CLI-19) ([e9bfbaf](https://github.com/sislelabs/kuso/commit/e9bfbafcd35d667153097a29887cbd57aaca7d45))
- Resolve compose defaults and gate unresolved or pass-through env (CLI-11, CLI-12) ([0d89ef5](https://github.com/sislelabs/kuso/commit/0d89ef5ec82842b3d00febe5eb54824af0bfbe9c))
- Refuse UDP ports and flag host-IP bindings in compose import (CLI-21) ([6f1ff28](https://github.com/sislelabs/kuso/commit/6f1ff28393620698bd8a9c4a6910568567b80bf7))
- Dedupe compose volume slugs and flag volumes shared across services (CLI-14) ([7edfb3e](https://github.com/sislelabs/kuso/commit/7edfb3eb05ad3c9e6b3881f680faecc0da8786ae))
- Keep custom-built datastores as services and flag dropped addon config (CLI-13) ([c39febb](https://github.com/sislelabs/kuso/commit/c39febb775eb99c636049cac8073fd4262ed0fa5))
- Map compose entrypoint+command onto kuso command, flag bare command (CLI-02) ([0d811b8](https://github.com/sislelabs/kuso/commit/0d811b826dcf2443549be71c752894ec20827840))
- Import compose mysql, mongodb, valkey and rabbitmq as managed addons (CLI-20) ([0ff0a62](https://github.com/sislelabs/kuso/commit/0ff0a62e7e3c8a6117db44bb4b6225ec4209e9a5))
- Stop the compose import endpoint reading server files (CLI-08) ([28214b6](https://github.com/sislelabs/kuso/commit/28214b65fdfbb1097f7aecced0b9621a775fc174))
- Dedupe compose service slugs against names already handed out (CLI-07) ([94036f6](https://github.com/sislelabs/kuso/commit/94036f6423a19f8e81f9c1ebde462e77ef2d5a1b))
- Keep printing kuso run -f logs past the 500-line tail (CLI-06) ([f88f60e](https://github.com/sislelabs/kuso/commit/f88f60e7a63be4b3ce84f3fa5b0a41de8f4941d0))
- Path-escape project and service in log request paths (CLI-18) ([f832d61](https://github.com/sislelabs/kuso/commit/f832d6107375f2ace7a62e0e37286dc79470bd3c))
- Stream backup downloads to disk without the API timeout (CLI-05) ([130ca04](https://github.com/sislelabs/kuso/commit/130ca042b3db40ef7a6e563bad2b33312d8085eb))
- Build a fresh resty request per API call (CLI-17) ([026fb64](https://github.com/sislelabs/kuso/commit/026fb64d5433196cfaf3ff88b196178788b0c28b))
- Match localhost dev rewrite on exact hostname (CLI-16) ([c0684af](https://github.com/sislelabs/kuso/commit/c0684af0746f38f0c65423dea5105ea9e16db550))
- Stop Coolify apps sharing a kuso service; fail unmapped items (CLI-01, CLI-10) ([7a1d635](https://github.com/sislelabs/kuso/commit/7a1d635b771cca84cd56fb49380a5da18c4a2804))
- Warn when the Coolify token would be sent over plain http (CLI-23) ([2d62392](https://github.com/sislelabs/kuso/commit/2d623921f6f6bbf0e7d9f383f80a0cac53a7d760))
- Write the Coolify migration report owner-only (CLI-19) ([1f0286f](https://github.com/sislelabs/kuso/commit/1f0286f1022d95add7cbd064ddaf050858196924))
- Single-quote the source URL in Coolify data-migration scripts (CLI-09) ([686feb7](https://github.com/sislelabs/kuso/commit/686feb7186f8485c73686df80a5518e1fcf11904))
- Migrate Coolify mysql, mongodb and clickhouse databases as addons (CLI-20) ([d7ee7de](https://github.com/sislelabs/kuso/commit/d7ee7dec4f1cbfd6c5f316da3d42028bed0cc3bd))
- Take the container side of a Coolify host:container port (CLI-22) ([d8ebc73](https://github.com/sislelabs/kuso/commit/d8ebc73442a95d0f81992ac5dfba8388f833e7a1))
- Dedupe Coolify project slugs against names already handed out (CLI-07) ([2f47e2f](https://github.com/sislelabs/kuso/commit/2f47e2f07dcfc6f3161e71cb0f5f1662cf090300))
- Hide secret-bearing fields on admin settings by default (WEB-24) ([3bca177](https://github.com/sislelabs/kuso/commit/3bca17797bda3c0dea5dab354cb562e5a17569f6))
- Only link incident PRs that point at github.com over https (WEB-22) ([7c062ab](https://github.com/sislelabs/kuso/commit/7c062ab385c2d05dab8b783580786eba5eb0ee82))
- Let UI-created services follow the project default branch (WEB-21) ([89e67d2](https://github.com/sislelabs/kuso/commit/89e67d29a6bad95c4e9dbe7d8fe9e1c5648c4cf5))
- Derive valid onboarding project names from repo names (WEB-20) ([99c21a4](https://github.com/sislelabs/kuso/commit/99c21a439efa682926b027dbd5b3b1b3ddd4bcf2))
- Handle null columns from no-result SQL statements (WEB-17) ([9f7b2c0](https://github.com/sislelabs/kuso/commit/9f7b2c0870b1b6f0dfcba3cee536c0066a0142b7))
- Only reverse cluster-DNS literals the server itself produced (WEB-16) ([4ea0aff](https://github.com/sislelabs/kuso/commit/4ea0aff3358a1963abba0c32e8ab7ca99dc8526d))
- Use console theme tokens instead of hardcoded hex (WEB-25) ([0409543](https://github.com/sislelabs/kuso/commit/04095430a048b83515c3443b0101c587f2e4884f))
- Validate and encode the reviewer token, and drop the session cookie (WEB-15) ([dce3591](https://github.com/sislelabs/kuso/commit/dce3591538e10c1be2df6a6cb51cc86bc4f8cfb0))
- Rebase subscription toggles on a fresh read (WEB-14) ([9c0ecde](https://github.com/sislelabs/kuso/commit/9c0ecde002ef20c977a5632491c3a35f884cb9fb))
- Pin addon data grid rows to their primary key (WEB-13) ([359c931](https://github.com/sislelabs/kuso/commit/359c931071d859dc6d7dd3a71c203e37c8c13da6))
- Keep a stale project settings form from reverting a config apply (WEB-12) ([219b34d](https://github.com/sislelabs/kuso/commit/219b34de478ffc0248a5dca6ca6f7df0b7728a4c))
- Confirm invite revoke and require email on user create (WEB-23) ([c4729d6](https://github.com/sislelabs/kuso/commit/c4729d63e5386c7a367d81c475d6a7457674d27f))
- Mask drain URL credentials and refuse renamed masked headers (WEB-10, WEB-18) ([9ef77a3](https://github.com/sislelabs/kuso/commit/9ef77a3ef863a6c83e881511c974fc505d051fe6))
- Disable settings save after a failed load (WEB-09) ([24e10dd](https://github.com/sislelabs/kuso/commit/24e10ddf1b4103f630a6ac3556ee52d5fff131bc))
- Hold the post-upgrade auto-reload while edits are unsaved (WEB-07) ([06d7a9e](https://github.com/sislelabs/kuso/commit/06d7a9e312473f9382964c45b326e55fa7ce18f6))
- Stop treating /projects/new as a project called new (WEB-08) ([ea811e5](https://github.com/sislelabs/kuso/commit/ea811e589dc5c16fa7cf0465f0a9176f10c46cfb))
- Invalidate project queries after a canvas delete (WEB-06) ([a5194f0](https://github.com/sislelabs/kuso/commit/a5194f03b683da01c9a43ce30a81db5736b2b64d))
- Mask addon connection values by default (WEB-04) ([8f1a885](https://github.com/sislelabs/kuso/commit/8f1a885fbc84288ff48d250fa38cbc238f3696c9))
- Require typed confirmation for sibling-addon restores (WEB-03) ([a00eb56](https://github.com/sislelabs/kuso/commit/a00eb56cc472a74fb4a634840728d70b23a1e9ba))
- Only send changed env vars from the env editor (WEB-02) ([3085e39](https://github.com/sislelabs/kuso/commit/3085e3963259a8352359dc016b8aad82e8eb7f5a))
- Stop the addon overlay settings tab render loop (WEB-01) ([483b2b1](https://github.com/sislelabs/kuso/commit/483b2b181c7b0e857d71c083fd98c948092b7914))
- Prune stale env hints and old dead-letter outbox rows (LOOP-25, LOOP-26) ([6e5f115](https://github.com/sislelabs/kuso/commit/6e5f115e6c7e49fdfda5c0e4e2d1f0cad60e3f9f))
- Refuse to keep masked drain credentials when the host changes (LOOP-23) ([bbbe747](https://github.com/sislelabs/kuso/commit/bbbe747c5ee2a7229976ee9df2aa60be175c2f4c))
- Run the shared pod-metrics fetch on its own context (LOOP-22) ([2757812](https://github.com/sislelabs/kuso/commit/2757812ec10127e08ad62d31574bc70542d6af95))
- Reattach the live env log tail after a container restart (LOOP-21) ([f153b9a](https://github.com/sislelabs/kuso/commit/f153b9aaaf12ef3de7b5754f0f005019a7228f2f))
- Ignore a previous lease tenure's late cleanup (LOOP-20) ([61bb76d](https://github.com/sislelabs/kuso/commit/61bb76d2b2a3a803641d81cc9979a4c4d0394442))
- Fit kuso-server shutdown inside the termination grace period (LOOP-19) ([c4f5463](https://github.com/sislelabs/kuso/commit/c4f546306c1e9c313cedb0efa391dbd039498eb6))
- Block CGNAT and other special-purpose ranges in the SSRF guard (LOOP-18) ([7465dc1](https://github.com/sislelabs/kuso/commit/7465dc169f4de7ba15083db1a357f0e8959eae7c))
- Persist node-join SSH host-key pins in a Secret (LOOP-17) ([71d61f3](https://github.com/sislelabs/kuso/commit/71d61f3ff1b648ef11e7a95674c40b34ae7ba388))
- Send the SPA security headers on direct .html requests (LOOP-16) ([c119dc9](https://github.com/sislelabs/kuso/commit/c119dc9a13b632c4c53d769fd5cb466a389e1695))
- Hold nodewatch pages during host-patch reboots (LOOP-15) ([4c2b9f7](https://github.com/sislelabs/kuso/commit/4c2b9f70f2c456ae59ecf776f408e4f53ab8d903))
- Drain removed nodes through the Eviction API (LOOP-14) ([48f9a82](https://github.com/sislelabs/kuso/commit/48f9a826721f53bc3a623e6a189d6255662a7035))
- Only auto-orphan-recreate on an explicit volumeClaimTemplates error (LOOP-13) ([3f3fae5](https://github.com/sislelabs/kuso/commit/3f3fae5570fb4b467035172f36b264844a65de98))
- Recover panics in per-rule, per-probe and per-env workers (LOOP-11) ([35d1738](https://github.com/sislelabs/kuso/commit/35d1738b687ce456aeda305cb83e98137fd76932))
- Give cluster-scoped alerts their own incident dedup key (LOOP-12) ([c093206](https://github.com/sislelabs/kuso/commit/c093206e53fb76b327b54cafdf477ed2416b8bdc))
- Serialize reboot-applies and make the drain wait or fail (LOOP-10) ([0664b12](https://github.com/sislelabs/kuso/commit/0664b122be06d6d7e3e6441afac6145e6522d2d0))
- Return the newest 200 kube events, not the first page (LOOP-09) ([a6f07b7](https://github.com/sislelabs/kuso/commit/a6f07b7592c1c2768f02b84ca11d9d437543cdef))
- Prefer a k3s agent token for joining nodes (LOOP-08) ([6c2e4b0](https://github.com/sislelabs/kuso/commit/6c2e4b02b379674e1528e00ce9c3fa466e2d30ab))
- Truncate error lines on rune boundaries (LOOP-07) ([3f11cd3](https://github.com/sislelabs/kuso/commit/3f11cd3a25afef2a9286c41accfd7a87605288a4))
- Truncate over-long log lines instead of ending the stream (LOOP-06) ([a28af87](https://github.com/sislelabs/kuso/commit/a28af878ad49e2c4ab43188da11e8002b51ecc68))
- Stop idle incidents from holding agent slots (LOOP-05) ([ffa1dbb](https://github.com/sislelabs/kuso/commit/ffa1dbb9d06d9404a2d964d7edf1b0d73bb9db48))
- Run the incident hook on whichever replica emitted the event (LOOP-04) ([99bfa63](https://github.com/sislelabs/kuso/commit/99bfa6381168aa3361b28b3b46aaf32fdab135a9))
- Report stale singleton loops in readyz without de-readying (LOOP-03) ([93a28bd](https://github.com/sislelabs/kuso/commit/93a28bdb9368c761452f12cc6ac42582f73054ba))
- Keep a failed host-patch apply reported as failed (LOOP-02) ([e7fc5bc](https://github.com/sislelabs/kuso/commit/e7fc5bc7a8f921c4f4dfba54ceb25d0773aacf52))
- Ignore alert recoveries in the incident hook (LOOP-01) ([aa25d12](https://github.com/sislelabs/kuso/commit/aa25d1286ba6dda81084a383f112043eece1142f))
- Drop Prometheus lifecycle API (OPS-02, partial) ([c403c2b](https://github.com/sislelabs/kuso/commit/c403c2bbc3d8b7b73541027fd2a7b8cb790a439b))
- Document that addon passwordSecret is postgres-only (OPS-20) ([ac30de2](https://github.com/sislelabs/kuso/commit/ac30de2c1617c9797ed4a8c13d70f52ae92176a8))
- Render project quota only into the project's own namespace (OPS-19) ([ec04b60](https://github.com/sislelabs/kuso/commit/ec04b608e06e2af5ccc72bde1ee3cba430bdab0a))
- Guard DB migrations against breaking the previous release (OPS-18) ([a9975ec](https://github.com/sislelabs/kuso/commit/a9975ec88153d3f706353147ec700bce51eee404))
- Pin upstream versions a fresh install pulls (OPS-10) ([ded7bc1](https://github.com/sislelabs/kuso/commit/ded7bc1a105e8e70f4853ee7a000be1e4ecc1178))
- Narrow kuso-server RBAC to what it writes (OPS-08) ([f593571](https://github.com/sislelabs/kuso/commit/f593571c01adb4ccb7295b0ed70501eefb716608))
- Harden the kuso-server container securityContext (OPS-15) ([e9b5bdc](https://github.com/sislelabs/kuso/commit/e9b5bdcdeb28e12fb9eacefa344efd9038f60cf0))
- Honour spec.registry in the buildkit push (OPS-14) ([ad07b97](https://github.com/sislelabs/kuso/commit/ad07b97af134a6f4e3fdad6f4d931590e2211936))
- Stop calling nodes/proxy after the first Forbidden (OPS-12) ([129cd6e](https://github.com/sislelabs/kuso/commit/129cd6e5465793c250b63388330b983a6020ac07))
- Accept shared secrets for cron onFailure signing keys in the CRD (OPS-11) ([78aface](https://github.com/sislelabs/kuso/commit/78aface99f067e02c70ed964cf15df0e9219d2b6))
- Catch more CRD tightening classes in crd-guard (OPS-09) ([e16c8a1](https://github.com/sislelabs/kuso/commit/e16c8a1daff1abe5bd7e84e0fbd15472779cee48))
- Harden release.json: digests, key check, breaking override, RBAC bundle (OPS-03, OPS-06, OPS-07, OPS-13) ([1085c1a](https://github.com/sislelabs/kuso/commit/1085c1a21d2e5a0e177c7580d9295a4c982bf3af))
- Verify CLI checksums and fix the source-build fallback (OPS-17) ([96104ee](https://github.com/sislelabs/kuso/commit/96104ee592dad4b774069c0718ca2d7307274df1))
- Make updater Jobs always terminate with a status (OPS-04, OPS-05) ([ef02216](https://github.com/sislelabs/kuso/commit/ef02216623dea78bbaf90e2156c3f5f01873764c))
- Keep the installed CRDs on a pinned downgrade (OPS-01) ([58722d0](https://github.com/sislelabs/kuso/commit/58722d0fb7d6ea02249bbc869d6cf7f9c09735f2))
- Default empty component images on the latest update path (OPS-16) ([5aa3ad4](https://github.com/sislelabs/kuso/commit/5aa3ad437e3ef2ad0a22a875ac3fa0d570a238d0))
- Reset securityContext when kuso.yaml omits it (LIFE-14) ([582f8a6](https://github.com/sislelabs/kuso/commit/582f8a622990b9f5697f7fcb904f720fae32b9cc))
- Match only this env's activator mirror in the sleep routing guard (LIFE-13) ([08f799d](https://github.com/sislelabs/kuso/commit/08f799db7e889a873c6ac4b094af2e8340974be2))
- Refuse a preview sync when the parent service GET fails (LIFE-12) ([1416dd8](https://github.com/sislelabs/kuso/commit/1416dd82cc3756f91435136f4a45488896813002))
- List envs live before the DeleteService cascade (LIFE-11) ([d56dea0](https://github.com/sislelabs/kuso/commit/d56dea0d9bb0809388c3219a53bbbca37af5fce7))
- Clean an env-group clone's env-scoped Secret on delete (LIFE-10) ([237fcb2](https://github.com/sislelabs/kuso/commit/237fcb2b79218e4ad254a2aa10f2a4894a8eb083))
- Stop reporting degraded and scaled-to-zero envs as active (LIFE-09) ([e7e814f](https://github.com/sislelabs/kuso/commit/e7e814f7e70900911948b7a02feeb54f3986cb6f))
- Warn when a new env's rescoped service URLs have no target yet (LIFE-04) ([fe37265](https://github.com/sislelabs/kuso/commit/fe372655429d66dac958f038437d71a8b0d76592))
- Move every generated env host on a baseDomain change (LIFE-05) ([7c2d7f2](https://github.com/sislelabs/kuso/commit/7c2d7f277031413e95985a8027577af3dff35553))
- Reserve the control-plane host and check host claims cluster-wide (LIFE-02, LIFE-06, LIFE-07) ([671c20c](https://github.com/sislelabs/kuso/commit/671c20ce428b5f502f7d1081f6886b6dcc780b05))
- Cache activator endpoint readiness per env (LIFE-03) ([86f58b3](https://github.com/sislelabs/kuso/commit/86f58b3c0c5dc57e9285db70b554c7c959fcedf1))
- Cap the activator's dial-retry loop at the hold budget (LIFE-08) ([d4b847a](https://github.com/sislelabs/kuso/commit/d4b847a9842434e2f4fff3456ba8724ac6d44f5d))
- Make wake scale up only a Deployment at 0 replicas (LIFE-01) ([2a71317](https://github.com/sislelabs/kuso/commit/2a71317a0708789efcc2821aac913efd7e97b1f6))
- Run Add's leftover-data preflight for env-group addon clones (DATA-10) ([290412f](https://github.com/sislelabs/kuso/commit/290412fecea801222622990e807fe2fd8a8b4d00))
- List and restore instance-shared tenants' per-database backups (DATA-06) ([b0fe38a](https://github.com/sislelabs/kuso/commit/b0fe38a94282eda300e93f560f95b1f62abba7e3))
- Snapshot addons referenced by secretKeyRef before deploy (DATA-05) ([b724b61](https://github.com/sislelabs/kuso/commit/b724b61cd9f245816fba31ffb65376c7d200b488))
- Restore, snapshot and download external Postgres through its DSN (DATA-07) ([efc8255](https://github.com/sislelabs/kuso/commit/efc8255063ac37f181e933f12d23223a3c31d17a))
- Refuse restore for kinds without an automated restore (DATA-12) ([fe08186](https://github.com/sislelabs/kuso/commit/fe08186c7a54d777898498ac7845083e97b8bd6a))
- Refuse to adopt a non-clone addon at the clone name; pipefail the seed (DATA-09, DATA-11) ([2080b61](https://github.com/sislelabs/kuso/commit/2080b61b105d4e1b233159808d03438eab978a9e))
- Resolve instance addon databases the way Add named them; keep the password on re-provision (DATA-02, DATA-14) ([c1d1944](https://github.com/sislelabs/kuso/commit/c1d19444ecf24b2f479ea5aee2c3fb0af45e5d6e))
- Withhold uncloned production addon conns from PR previews (DATA-03) ([68e0750](https://github.com/sislelabs/kuso/commit/68e075009305d88ab854e56c4aeab40ad6d997f7))
- Withhold uncloned production conns from isolated envs on service propagation (DATA-03, DATA-04) ([e5c5b40](https://github.com/sislelabs/kuso/commit/e5c5b403a583321918e7949ce0576f6eb5dd3f59))
- Serialise addon env refresh per project and read addons live (DATA-13) ([892ff88](https://github.com/sislelabs/kuso/commit/892ff88605303021b2a3a802bba6ed4d027471dd))
- Clear env subscription mirrors on addon delete and filter refresh by the service (DATA-08) ([51c303c](https://github.com/sislelabs/kuso/commit/51c303c2432a46adcbdd9f4a4610eb46ad54a5e8))
- Keep production secrets and conns off previews in addon env refresh (DATA-01, DATA-03, DATA-04) ([d358c35](https://github.com/sislelabs/kuso/commit/d358c35db7e777b7e4336830dff5639895c52c3f))
- Use a unique delivery id in the dedup check test (BUILD-02) ([c40e991](https://github.com/sislelabs/kuso/commit/c40e991855726ddfca511c55b077bb5e1921b3f9))
- Test that the webhook dedup check does not record the delivery (BUILD-02) ([3749819](https://github.com/sislelabs/kuso/commit/3749819c500f25637edf394e5c402a6096680594))
- Fetch a preview's PR head ref when its branch or SHA is not in the base repo (BUILD-12) ([840300c](https://github.com/sislelabs/kuso/commit/840300cc2cb18312e982077d27426f106ec9a1d5))
- Keep dry-run builds out of the image retention window (BUILD-11) ([a50d6b7](https://github.com/sislelabs/kuso/commit/a50d6b7581a46dcd9c9fb69e93b3e8d9f6c41624))
- Say when a succeeded build was not deployed anywhere (BUILD-10) ([8bee1e8](https://github.com/sislelabs/kuso/commit/8bee1e8d810749e4365b62d4518c1309eee8ab5a))
- Order builds by a sub-second trigger stamp (BUILD-09) ([0b20d9a](https://github.com/sislelabs/kuso/commit/0b20d9a0024881c494866dceebea130ce05a3bdc))
- Re-read the build before stamping it running (BUILD-08) ([e8f9c26](https://github.com/sislelabs/kuso/commit/e8f9c26ccf0081b84bc8a854bbc849b81391f3ff))
- Let a running release hook finish when its build is cancelled (BUILD-07) ([5972659](https://github.com/sislelabs/kuso/commit/59726596814c2a3796f8250b6decad3ab4b5871b))
- Select and stamp build service labels with one clamp (BUILD-06, BUILD-13) ([4686fb1](https://github.com/sislelabs/kuso/commit/4686fb10f2456e4f0c7ca512dd189442c3d148b7))
- Bound promotion retries and never recreate a succeeded build's Job (BUILD-04) ([b53b643](https://github.com/sislelabs/kuso/commit/b53b64387270b41ff674238ed09577bfa730e692))
- Scope atomic promotion waves by preview PR as well as branch (BUILD-03) ([8e56c29](https://github.com/sislelabs/kuso/commit/8e56c29aea5239a22a1d9dcd6b7549c98c3fb575))
- Record webhook deliveries for dedup only after dispatch succeeds (BUILD-02) ([5eb4621](https://github.com/sislelabs/kuso/commit/5eb46217d8f2e5b54fbfa3b46e7e78aa6300de09))
- Ignore unmarked push builds when serving a PR preview (BUILD-01) ([cda230e](https://github.com/sislelabs/kuso/commit/cda230e75e95ff47d4f22efb8991cf3095a70cc8))
- Limit project-scoped editors to repos the project already uses (AUTHZ-01) ([c2fe725](https://github.com/sislelabs/kuso/commit/c2fe725be30cc2b755dbd562a401930b8e60d60e))
- Stop re-created project names inheriting the old project's data and history (AUTHZ-04) ([92598e7](https://github.com/sislelabs/kuso/commit/92598e7ba315a9096992498a0f568f2366240f64))
- Require project admin to move an addon's backup bucket (AUTHZ-02) ([f755cb6](https://github.com/sislelabs/kuso/commit/f755cb692fdb34884bc669283f22f99a27e1da4a))
- Keep pending sign-ups off repo probes, status, and token minting (AUTHZ-05) ([8023d7a](https://github.com/sislelabs/kuso/commit/8023d7a103fddad993747486d9b23e3080d4f7d8))
- Confine proxied addon console cookies and sandbox its data documents (AUTHZ-03) ([4fb4d60](https://github.com/sislelabs/kuso/commit/4fb4d60e1ae8257ffeb861d03dd92f0b59383e97))
- Apply the deployed-branch filter to deploy-hook ?branch= (AUTHZ-08) ([dc1a981](https://github.com/sislelabs/kuso/commit/dc1a981d1526aa96a0168f4be85bff507e58c173))
- Use strict env ownership check when listing service pods (AUTHZ-07) ([d49076f](https://github.com/sislelabs/kuso/commit/d49076f77818b5401beda75091363b787aa7fecf))
- Scope grant removal to the URL project (AUTHZ-06) ([39835bf](https://github.com/sislelabs/kuso/commit/39835bf3c8a4e79cc0f911b1b62303f8b56ec129))

### ✨ Features
- Add an optional expected-list precondition to subscription PUTs (WEB-14) ([87386bd](https://github.com/sislelabs/kuso/commit/87386bdcfcf5d30410280de7255e4bd078171c8c))
- Add a timestamp-bound drain signature header (LOOP-24) ([ba7d3f4](https://github.com/sislelabs/kuso/commit/ba7d3f4894456213d8b7a8049553e488bf57438f))

### 🐛 Bug Fixes
- Fix the --allow-unresolved-env help text placeholder (CLI-11) ([5b73581](https://github.com/sislelabs/kuso/commit/5b73581a24936838cdd6435adb136da2fc6391e7))
- Fix false token-redeemed toast and stale SSH validation in node join (WEB-11, WEB-23) ([4a9c12c](https://github.com/sislelabs/kuso/commit/4a9c12cb76bdb71668fb32898d4d13f590f1812e))
- Fix addon deep-links and stop closed overlays reopening (WEB-05, WEB-19) ([d95e048](https://github.com/sislelabs/kuso/commit/d95e04850db234ad98bcc211be12db5398e0ad91))
- Fix the SetEventHook comment after the leader gate removal (LOOP-04) ([06f2c2e](https://github.com/sislelabs/kuso/commit/06f2c2e35253f8700268b15af98f756a17bea6d9))

### 🧹 Chores
- Remove the stored token on remote delete and add kuso logout (CLI-15) ([6ce233e](https://github.com/sislelabs/kuso/commit/6ce233e6d0eade3bfb03d840b946377753f1a324))

## [0.32.4] — 2026-11-03

### Other
- Sync embedded install-cli.sh with hack/install-cli.sh ([876f226](https://github.com/sislelabs/kuso/commit/876f2262f05970b453dafa80737091eb16dd8a8c))
- Stop the apply-updates drain from evicting its own pod ([72d7dc5](https://github.com/sislelabs/kuso/commit/72d7dc5e32f9cf55e20c2ea821164aa6e87c2be2))

## [0.32.3] — 2026-10-25

### Other
- Bring the web UI to parity with the CLI ([4d0c26c](https://github.com/sislelabs/kuso/commit/4d0c26c10b237fd6c2decedcb0258ccf8b2e971a))
- Return 404 for unknown env-group services and allow any-env audit lookups ([a049913](https://github.com/sislelabs/kuso/commit/a049913afc8c915da3e326e98ffcd7e6ec058237))
- Bring the CLI to parity with the web UI ([bc0f83b](https://github.com/sislelabs/kuso/commit/bc0f83b332798fd5844528bdf79a11b32b5dd378))
- Publish Windows CLI binaries and detect Git Bash in install-cli.sh ([5f989d3](https://github.com/sislelabs/kuso/commit/5f989d34e3cf78a1f30ea553c4785ffcb64da694))

## [0.32.2] — 2026-10-24

### 🐛 Bug Fixes
- Fix GitHub App manifest and single-node buildkitd scheduling ([d3d9ae7](https://github.com/sislelabs/kuso/commit/d3d9ae793fb99eccc43756eedc3797f5643db667))

## [0.32.1] — 2026-10-22

### Other
- Detect .NET projects and build them with buildpacks ([b0ca608](https://github.com/sislelabs/kuso/commit/b0ca608f8a842aa7fc025a95f462becce2413bc2))

## [0.32.0] — 2026-10-15

### Other
- Clear git env before the pre-push hook runs Go tests ([9b40974](https://github.com/sislelabs/kuso/commit/9b40974d317557eedd34d7ea7da39f05bda58398))
- Trust X-Forwarded-For only from the Traefik ingress pods ([1bb221e](https://github.com/sislelabs/kuso/commit/1bb221e084384aec5596a0e9d380b2d7bb50b02a))
- Scope kuso-server RBAC, isolate the activator and verify release bundles ([40ff8af](https://github.com/sislelabs/kuso/commit/40ff8af4f2d3f12e31130ebdf6b95001970b89a6))
- Keep production credentials and images out of non-production envs ([d5e65fc](https://github.com/sislelabs/kuso/commit/d5e65fcbce55eb56332bc5fa7bc7d181beab3334))
- Stop one client IP locking out logins and stop leaking JWTs to addon UIs ([f9fd55f](https://github.com/sislelabs/kuso/commit/f9fd55f4c34dcac13da31d79cbb4a312271cf32c))
- Keep fresh log lines on prune and stop one long line failing a batch ([3f09a36](https://github.com/sislelabs/kuso/commit/3f09a36f90dd47f1fec49d9b447d103d4ecdf2dc))

### 🐛 Bug Fixes
- Fix backup retention, sibling restores and instance PG connection setup ([ba1ca3c](https://github.com/sislelabs/kuso/commit/ba1ca3cf1d1f5bd3717e19a579d168db930713a3))
- Fix cancel, rollback, image sweep and clone gaps in the build pipeline ([20980b8](https://github.com/sislelabs/kuso/commit/20980b86b50ca56d5ae700a0d31e4ee08d283503))

## [0.31.0] — 2026-10-08

### Other
- Stop one app's load from taking down the shared ingress ([90f4a0a](https://github.com/sislelabs/kuso/commit/90f4a0a13e485ffc0d5f5ec3bfb585c015a8d6f7))

## [0.30.0] — 2026-10-08

### Other
- Make autoscaling speed configurable per service ([427130e](https://github.com/sislelabs/kuso/commit/427130ebf62dc53db3566a275fd7dc4f9437349e))

## [0.29.0] — 2026-10-08

### Other
- Sweep orphaned registry repos and keep audit rows without a user ([8dbaa93](https://github.com/sislelabs/kuso/commit/8dbaa930a98cc86d6da7c2eafc74a89a93657634))
- Clear notifications without a confirmation step ([6890bee](https://github.com/sislelabs/kuso/commit/6890bee2ecbc5e624576de4cbbdfc8a84410c850))
- Run the sandbox on port 80 and restart pods on a new image ([4177cf2](https://github.com/sislelabs/kuso/commit/4177cf27d2313c26ef59acb7dea41dea98baddcb))
- Print http links for hosts served without TLS ([e75980e](https://github.com/sislelabs/kuso/commit/e75980e85847ff514bb9578ebc24e3b2249ffa5a))
- Deploy GitHub repos without a GitHub App ([c2dc92d](https://github.com/sislelabs/kuso/commit/c2dc92d02aaa7b0dd6b085211c76aa3bb3879495))
- Allow the GitHub App manifest form through the CSP ([c1ac4f3](https://github.com/sislelabs/kuso/commit/c1ac4f3b1c7ec7fdb2f0b96f54ec165166810849))

### ✨ Features
- Add a Docker sandbox for end-to-end testing ([8a98b41](https://github.com/sislelabs/kuso/commit/8a98b412a33bf3b8026531007983adad787b9c18))

### 🐛 Bug Fixes
- Fix findings from the 2026-10-07 platform review ([0b1098b](https://github.com/sislelabs/kuso/commit/0b1098b5ee17b06e3ec3f82073f9b619d26b61d4))

## [0.28.2] — 2026-10-03

### Other
- Reject malformed refs and allow rebuilding an already-built commit ([0487b74](https://github.com/sislelabs/kuso/commit/0487b743576c776b7d54c6f1829b86051e154348))

## [0.28.1] — 2026-10-03

### 🐛 Bug Fixes
- Fix deploy lifecycle defects found by the e2e run ([81e340a](https://github.com/sislelabs/kuso/commit/81e340a07fff9306764af4f996b5ade5a3ba759d))

## [0.28.0] — 2026-10-03

### ✨ Features
- Add uptime checks with Discord down and recovered alerts ([c6fc977](https://github.com/sislelabs/kuso/commit/c6fc9770dd00653c5d6fb1b807b9158eabd0603e))

## [0.27.8] — 2026-10-01

### Other
- Clone build maps before handing a build to the detached promoter ([c89c321](https://github.com/sislelabs/kuso/commit/c89c32161b414ac9b1229e16bca10070ac7fe5ae))
- Guard charts against null blocks and tighten CLI and MCP output ([6bab624](https://github.com/sislelabs/kuso/commit/6bab6247f84c580cd4a380fa0eb785b8886c7b39))
- Show query failures and fix small contract bugs in the web UI ([3d4ca65](https://github.com/sislelabs/kuso/commit/3d4ca652a212dc82e27524b42776273d6d0208b5))
- Recover goroutine panics and fix retries, leaks and sweeps in background loops ([9c324e4](https://github.com/sislelabs/kuso/commit/9c324e42e85662746e2c3f55c736ffbac3708b94))
- Run backup-script tests under bash before busybox ([d832987](https://github.com/sislelabs/kuso/commit/d8329876af64e2643c848784b923b491e010e3e0))

### 🐛 Bug Fixes
- Fix backup download status, secret overwrite and config exposure in data paths ([d32ecd1](https://github.com/sislelabs/kuso/commit/d32ecd10d2a766c38b29898e69487d012bc9890d))
- Fix CLI dry-run, confirmations and docs drift; gate releases on CI ([a00e533](https://github.com/sislelabs/kuso/commit/a00e53324d18611a6a989c56efaf526f9bf31b70))
- Fix confirm dialog, stale canvas and lossy settings forms in the web UI ([682ffaa](https://github.com/sislelabs/kuso/commit/682ffaa27f52a4ea69edbc460305ba24eb551254))
- Fix builds, log streams, addons and settings writes in server background paths ([c5a750e](https://github.com/sislelabs/kuso/commit/c5a750edb85afa98c29f26dc311ee7144eb1cbc6))
- Fix service rename, revision revert and name limits in the control plane ([c96da3b](https://github.com/sislelabs/kuso/commit/c96da3bb0809f343b0f0e67852b799428422cfa9))
- Fix chart churn, shared-disk rollouts and cron env in operator charts ([01e1836](https://github.com/sislelabs/kuso/commit/01e18368d6f5ba43a82a4b28f5cc8c6b5be1739d))

### 🧹 Chores
- Remove July review docs superseded by the consolidated open-findings list ([c034ce7](https://github.com/sislelabs/kuso/commit/c034ce74090ff7ef1b3936575ce3d87cc10d3d9a))

## [0.27.7] — 2026-09-30

### Other
- Keep live build logs and say when a build log has expired ([8c60ba3](https://github.com/sislelabs/kuso/commit/8c60ba319b6895cc91520cc2cec2bebc122e3661))
- Let kuso-server read cert-manager Certificates ([ddb9308](https://github.com/sislelabs/kuso/commit/ddb9308a70af6961022ba06b0853a94a7b1cffc0))

## [0.27.6] — 2026-09-30

### Other
- Find node-local data from PVCs instead of listing PersistentVolumes ([4c00978](https://github.com/sislelabs/kuso/commit/4c00978aec4b94f113d8e7af303014b4267bd4ec))

## [0.27.5] — 2026-09-30

### Other
- Harden rollback, add restart and release retry, surface build state ([a476045](https://github.com/sislelabs/kuso/commit/a47604599c321af0f288d58cb783e2478650f20b))
- Purge stale data when creating a PR preview addon clone ([3907802](https://github.com/sislelabs/kuso/commit/3907802913ee16b8f7398d9b8cc3f636bef3cf78))
- Confirm destructive maintenance actions and show backup, orphan and update state ([734ef6f](https://github.com/sislelabs/kuso/commit/734ef6f61a0f8a7f684ac15ec84b3481613a7060))
- Guard addon data on re-add, node removal and orphan cleanup ([8e88f8b](https://github.com/sislelabs/kuso/commit/8e88f8b64f8e079699d4b8617c130fe8aae9d3d4))
- Make non-production sleep a toggle in service settings ([b9d3a40](https://github.com/sislelabs/kuso/commit/b9d3a40b03d5ac94ab72f499e7f50661f2d402c3))
- Open onboarding to editors and tidy GitHub and addon flows ([89a0921](https://github.com/sislelabs/kuso/commit/89a0921b103d8b3a4897b39b41ea71db09524790))
- Wire build-history cleanup into service delete ([07ee3f3](https://github.com/sislelabs/kuso/commit/07ee3f3329281c1c437e282d7e3c839731678898))
- Mask cron failure webhooks and audit destructive deletes ([bfd31f3](https://github.com/sislelabs/kuso/commit/bfd31f3e9b42fd65f766f1478384366e2048c065))
- Reclaim preview volumes, external addon secrets and build history on delete ([3ff2414](https://github.com/sislelabs/kuso/commit/3ff2414e879d9bc02a03877610576b52e304e6ed))
- Show live build, release failures and config history on Deployments ([7ac6bf7](https://github.com/sislelabs/kuso/commit/7ac6bf75272dc93c906b3e55538aae30daa865e2))

### ✨ Features
- Add restart, wake and crash banner to the service overlay ([41e5b9d](https://github.com/sislelabs/kuso/commit/41e5b9d031f246ad1d9b3fd1e47ad895d55e7c3b))

### 🐛 Bug Fixes
- Fix the overlay render loop and tidy live-build and backup rows ([e0949e8](https://github.com/sislelabs/kuso/commit/e0949e8c754643fcacf95c01f106764e814596ad))

## [0.27.4] — 2026-09-29

### Other
- Simplify the Variables tab into one list ([fde8787](https://github.com/sislelabs/kuso/commit/fde8787b1a8f4dee7b5b7f1d905ea9bfce087f67))

## [0.27.3] — 2026-09-29

### Other
- Give cron and run pods public egress, fix instance SQL browser ([a9c5591](https://github.com/sislelabs/kuso/commit/a9c559118ed2567868a031c22a9f355896c36bfc))

## [0.27.2] — 2026-09-28

### Other
- Fill project and service into crash-card fix commands ([0eff765](https://github.com/sislelabs/kuso/commit/0eff765e164f672b1ff49259c6d009ad771029b9))

## [0.27.1] — 2026-09-28

### Other
- Watch pods in every namespace for crash alerts, skip Job pods ([f5b6744](https://github.com/sislelabs/kuso/commit/f5b6744d301c4e3aedad9d0375e63ad2d2977179))

## [0.27.0] — 2026-09-28

### Other
- Run addon admin commands on the CloudNativePG primary ([d5965bf](https://github.com/sislelabs/kuso/commit/d5965bf234c7c810fd5c56a330a9eaf892d923b1))
- Map compose env by variable shape and diagnose missing capabilities ([bb00193](https://github.com/sislelabs/kuso/commit/bb00193253958fa8588fc351fb575ec5ceb7f158))
- Alert on 5xx rate, p95 latency, certificate expiry and DNS mismatch ([25ec5a3](https://github.com/sislelabs/kuso/commit/25ec5a393f6422b95ab349bc20c801d952262f68))
- Let kuso-server delete the namespaces it creates ([da163f9](https://github.com/sislelabs/kuso/commit/da163f98b305d770e5b5ed1085b7c119fc03d498))

### ✨ Features
- Add watch paths, private registries, CI gating, plan diffs, DX fixes ([ee8d9da](https://github.com/sislelabs/kuso/commit/ee8d9da43ee91ef806ba40258b6f02289e6120e2))
- Add log drains and a metrics export endpoint ([e83531b](https://github.com/sislelabs/kuso/commit/e83531b23ee7921235f323e4f76d082e7f78e984))

## [0.26.18] — 2026-09-28

### Other
- Reap snapshot Jobs and report shared-key resyncs ([538a7de](https://github.com/sislelabs/kuso/commit/538a7de6ab3eb4cebdb111a15c2fddf5802ad48f))

## [0.26.17] — 2026-09-28

### Other
- Match wildcard hosts on wake, heal old clones, size marketplace apps ([3021b86](https://github.com/sislelabs/kuso/commit/3021b8642fca0006d1376ced39ee897755f51805))
- Pick the pg_dump client by server version in backups and snapshots ([876cf93](https://github.com/sislelabs/kuso/commit/876cf936c5fa572bc556267dd5fbe6516c18d74b))
- Retry a failed release Job instead of reusing its failure ([b84e2e6](https://github.com/sislelabs/kuso/commit/b84e2e60d7a6b2ac67460b933b4fa049b47f5ef5))
- Report an unset subscription as everything it mounts ([75760d5](https://github.com/sislelabs/kuso/commit/75760d55491d712aca8760a02e107ebb10850c89))

## [0.26.16] — 2026-09-28

### Other
- Finish project delete cleanup when a leftover can't be removed ([c8721ed](https://github.com/sislelabs/kuso/commit/c8721ed158b91a68c1e926e419f8965ffe6382c8))

## [0.26.15] — 2026-09-28

### Other
- Fall back to v1 Endpoints when EndpointSlices are forbidden ([ec83980](https://github.com/sislelabs/kuso/commit/ec839807030a74904de14ceed8d0b403fb842cb1))

## [0.26.14] — 2026-09-28

### Other
- Route user /healthz to the app and read readiness from EndpointSlices ([8dc86ac](https://github.com/sislelabs/kuso/commit/8dc86acee2c8159f1088dbe661613ffb53c5e1b7))

## [0.26.13] — 2026-09-28

### Other
- Give new services a default pod size ([3ce96a1](https://github.com/sislelabs/kuso/commit/3ce96a18563aaf412992a8b01e78768634ee3386))
- Sleep non-production envs by default and allow sleep with autoscaling ([1a8e917](https://github.com/sislelabs/kuso/commit/1a8e917e0d561001c4ab3c6bd0e11bb051c3c854))
- Drop a native env clone's conn Secret and data PVCs on delete ([76b7935](https://github.com/sislelabs/kuso/commit/76b7935f13d003a14bc087237b34305b9fb8e716))

### 🐛 Bug Fixes
- Fix the remaining e2e findings and record revisions for all edits ([fc982f2](https://github.com/sislelabs/kuso/commit/fc982f2c735b96a760db1408fce11aab07ec590d))

## [0.26.12] — 2026-09-28

### Other
- Stop Discord cards repeating themselves; fix env-group release race ([5879267](https://github.com/sislelabs/kuso/commit/58792675a20c1abcce5587a35cb22d80f70df7c6))

## [0.26.11] — 2026-09-28

### Other
- Report shared-secret subscribers and correct the skill's defaults ([8ff382b](https://github.com/sislelabs/kuso/commit/8ff382b1691d68bff677e8b301892cf567f0bcee))
- Explain release-hook failures and drop clone tokens on every exit ([543ca48](https://github.com/sislelabs/kuso/commit/543ca483fca13a737872ac3441893bc1733eacbd))
- Isolate PR previews from production addons and shared secrets ([2956754](https://github.com/sislelabs/kuso/commit/2956754a98f723f956002fcd24ac7a0be151f12c))
- Delete env-group clone services through DeleteService ([f22deb6](https://github.com/sislelabs/kuso/commit/f22deb6b49e5644e9d796f597b2a3c7c47d23a58))
- Seed env DB clones with a version-matched pg_dump ([ba38d83](https://github.com/sislelabs/kuso/commit/ba38d834a96b23f95de09d088b974c988cffda0b))

## [0.26.10] — 2026-09-28

### Other
- Wait for addons before kuso run and cron commands start ([c33bb25](https://github.com/sislelabs/kuso/commit/c33bb254fbe31bb61a476a81106fbffd19c5ac15))
- Put a plain one-line summary in the Discord message content ([7299a57](https://github.com/sislelabs/kuso/commit/7299a57015ba7c51ac7ec0dcc283dd7232e589c9))

### 🐛 Bug Fixes
- Fix server-side addon access for custom-namespace projects ([80e0988](https://github.com/sislelabs/kuso/commit/80e0988a1f381c2513973700ed328fc3d8d8ec4b))
- Fix env isolation, seed networking and multi-repo service add ([e2ebf54](https://github.com/sislelabs/kuso/commit/e2ebf54cc3fb01aed168bfb58c024907ee502525))

## [0.26.9] — 2026-09-28

### Other
- Reclaim PVCs, conn and TLS secrets on env-group delete ([f45889e](https://github.com/sislelabs/kuso/commit/f45889e59d2cd5af746ef3b9001ceb34150f327b))

## [0.26.8] — 2026-09-28

### Other
- Redesign notification cards and fix delivery bugs ([7f511d5](https://github.com/sislelabs/kuso/commit/7f511d512b1606b82530fe7f1376ec767c3661c2))

### 🐛 Bug Fixes
- Fix(builds): backfill the hold stamp on upgrade, correct the third OOM surface ([3789c9a](https://github.com/sislelabs/kuso/commit/3789c9aa0199fb95977297315530474892ece26a))
- Fix(builds): bound the promotion hold, cap BuildKit parallelism, correct the OOM advice ([f9337f6](https://github.com/sislelabs/kuso/commit/f9337f6574959d963bc7334a56e60477b7d97192))

### 👷 CI
- Ci: remove the tag-triggered release workflow ([1273f56](https://github.com/sislelabs/kuso/commit/1273f56317d717853914bb4ba28be11ceb9a929d))

## [0.26.7] — 2026-09-23

### Other
- Validate addon version and cron image to block helm manifest injection ([0eafefc](https://github.com/sislelabs/kuso/commit/0eafefc315c5ac5df356e107faf4b76b9a301661))

### ⚡ Performance
- Perf(health): keep helm release Secrets out of the Secret informer ([87e4c96](https://github.com/sislelabs/kuso/commit/87e4c96e8a2b1f28df878d7f80570ac5c304ec5a))
- Perf(health): stop listing every Secret payload on each reconcile scan ([83838d6](https://github.com/sislelabs/kuso/commit/83838d6a4b4ce13250cd151e5a14669679c41524))

### 🐛 Bug Fixes
- Fix(web): show an error state when a query fails ([a48a04c](https://github.com/sislelabs/kuso/commit/a48a04ceaa68ae12241a25165945afa6a3531a6d))
- Fix(cli): add get crons and show false for unsuspended crons ([b4c19f0](https://github.com/sislelabs/kuso/commit/b4c19f07d26a73775dbe6ab097409792ee5bcec4))
- Fix(cli): parse day and week units in logs search --since/--until ([cdc2550](https://github.com/sislelabs/kuso/commit/cdc2550d10e20be6f6c6551702dd88dcda762eb2))
- Fix(cli): honour -o on notifications list and get ([19a52ce](https://github.com/sislelabs/kuso/commit/19a52cee16e59eb33cb5cc9ca84a84b0dd70d0f8))
- Fix(cli): add run list so it no longer creates a run ([4f9bf1f](https://github.com/sislelabs/kuso/commit/4f9bf1f24c5512b6deafd1d0cf91b10272274253))
- Fix(cli): reject unknown subcommands and stray positional args ([77d0c13](https://github.com/sislelabs/kuso/commit/77d0c133ad6bb6bcac635dcf6b0a1be6a5657c5e))
- Fix(api): honour repo.defaultBranch on service create ([c920b3a](https://github.com/sislelabs/kuso/commit/c920b3abe6b57de3535ff8e1a5fe760977d8d2e7))
- Fix(web): say the Variables tab edits service-wide values ([4a2c856](https://github.com/sislelabs/kuso/commit/4a2c856359e10b3bbb39e1f6c02a57aac7a14a18))
- Fix(api): keep unsent pooler fields on addon update ([829cac8](https://github.com/sislelabs/kuso/commit/829cac8e2203f4005151fbc153229b548d5fa473))
- Fix(web): wrap cluster config saves in the settings envelope ([754ac42](https://github.com/sislelabs/kuso/commit/754ac42b333a5e82e43859990e4ae45a6ec084bc))
- Fix(web): send admin password reset to the password route ([f264329](https://github.com/sislelabs/kuso/commit/f264329ef386b34c70137ad84628f245ecc61f26))
- Fix(operator): normalise volume accessMode and reject unknown values ([ec3c6d6](https://github.com/sislelabs/kuso/commit/ec3c6d67d88ef7c759588869ca3171dc45ce4285))
- Fix(operator): gate env PDB and topology spread on the replica floor ([ef9508f](https://github.com/sislelabs/kuso/commit/ef9508fa086e55670b3b8e592380ec15865a749c))
- Fix(operator): route custom-namespace sleep/stop ingress to a reachable activator ([f6961ba](https://github.com/sislelabs/kuso/commit/f6961ba3b944a1ab7946933660a9db47f94e1b1a))
- Fix(operator): declare the repo fields the server writes in the CRD schemas ([9b594eb](https://github.com/sislelabs/kuso/commit/9b594eb307d017dc6227f8a966412e2d37047db5))
- Fix(imagerelease): run release hooks off the heartbeat tick ([5359bc3](https://github.com/sislelabs/kuso/commit/5359bc349c6fed8c128e957af6061136c81a5fd5))
- Fix(backups): alert when backup health can't read a check for 3 ticks ([a983424](https://github.com/sislelabs/kuso/commit/a983424fc352f60fcfd3e77b1220e92fa8351568))
- Fix(backups): sync custom-namespace S3 secret copies on settings save ([ec4fb6a](https://github.com/sislelabs/kuso/commit/ec4fb6aa707642bab41578a00cc368c286f63c25))
- Fix(backups): keep backup health state when an apiserver read fails ([98f345f](https://github.com/sislelabs/kuso/commit/98f345fcea3425c4be95e3dfbc46da180059ced0))
- Fix(backups): list the newest backups instead of the oldest 1000 keys ([9bb9857](https://github.com/sislelabs/kuso/commit/9bb98579a7118ed2fd8ab96b4f4345ed23998e36))
- Fix(activator): stamp last-activity before scaling a woken service up ([c0f353d](https://github.com/sislelabs/kuso/commit/c0f353dfe4def6dbcbeb59604eaf81397e387d9c))
- Fix(runs): garbage-collect finished KusoRuns and skip them in the poller ([2b87104](https://github.com/sislelabs/kuso/commit/2b87104246b8bafd2b1e73910b2a8020a8df0126))
- Fix(builds): stop the orphan sweep reaping live helm releases ([a18b067](https://github.com/sislelabs/kuso/commit/a18b067960b99bb552a55d80a27204e01870fa59))
- Fix(errors): match error class names such as TypeError ([6e83682](https://github.com/sislelabs/kuso/commit/6e836828be528e629e8c81c7a6b6c752e3a81c26))
- Fix(errors): let errorscan catch up instead of trailing the prune edge ([6a8e721](https://github.com/sislelabs/kuso/commit/6a8e721f5b30822a259400901c42e1a62d909f1d))
- Fix(errors): look up error groups by the FQ service name ([44553bf](https://github.com/sislelabs/kuso/commit/44553bfc919102c3dfb085cf7b48a10b0b8c65ce))
- Fix(logship): ship each container's log once instead of re-tailing it ([34d2d20](https://github.com/sislelabs/kuso/commit/34d2d20b3cff0fd30f1fb7f4f095cebe1ebb1828))
- Fix(backups): make retention prune delete expired backups ([2da9f19](https://github.com/sislelabs/kuso/commit/2da9f197090713902aff63f9ac8820c10acbce53))
- Fix(cli): show the addon source for addon-supplied env vars ([23f4ff8](https://github.com/sislelabs/kuso/commit/23f4ff82520f7d491167fab7dd966f015fa2c2cf))
- Fix(web): keep addon and managed vars out of bulk env edits ([1325161](https://github.com/sislelabs/kuso/commit/13251619b065ce6a5afb85c67590a84421178c15))
- Fix(github): refuse a preview whose database clone fails ([44769a7](https://github.com/sislelabs/kuso/commit/44769a72f5fd62e7e57b99ff247f3b9f7522465b))
- Fix(addons): refuse isolated envs whose explicit refs would stay on production ([f71bdee](https://github.com/sislelabs/kuso/commit/f71bdeeffaa6998df8428d19912ba931e3c312ab))
- Fix(addons): stop mounting sibling addons that share a subscribed prefix ([72d3cff](https://github.com/sislelabs/kuso/commit/72d3cffd0a9900f15fc3597e787d2580e9acad7b))
- Fix(spec): keep service crons out of apply prune and export ([4f62b84](https://github.com/sislelabs/kuso/commit/4f62b846cd3a1abd91cb138ae3f57934a8adb922))
- Fix(spec): keep env-scoped clones out of apply prune and export ([d4bbab8](https://github.com/sislelabs/kuso/commit/d4bbab86acce32845a1e42572b311c7132c835e8))
- Fix(projects): keep env-scoped addons while a sibling env still uses them ([1f0be4c](https://github.com/sislelabs/kuso/commit/1f0be4c8d1546aedcdba839bccbf1157d380131f))
- Fix(addons): keep a reattached instance database when re-add fails ([62ded38](https://github.com/sislelabs/kuso/commit/62ded38492c81645a7f492c9bbebaf60dbdb78b2))
- Fix(addons): refuse instance databases owned by another project ([30eb2bc](https://github.com/sislelabs/kuso/commit/30eb2bc2a4e16822694692f13f008f35326742d3))
- Fix(api): redact repo URL credentials for every caller ([85c7570](https://github.com/sislelabs/kuso/commit/85c75705df3c415199f09275921b13fa4dcbd26d))
- Fix(builds): scrub clone credentials from the build workspace ([a6987e6](https://github.com/sislelabs/kuso/commit/a6987e6e6f4c7499a606bff57f374c61955abc88))
- Fix(builds): mint GitHub clone tokens only for github.com repos ([0e4498a](https://github.com/sislelabs/kuso/commit/0e4498a97dc98b475e8f20ee6ac24c57418d27e7))
- Fix(auth): stop user:write holders from granting beyond their own perms ([3026e37](https://github.com/sislelabs/kuso/commit/3026e3700ebb076c3b60f730d01219a9cb12ba37))
- Fix(addons): verify ownership before listing addon pods ([bf2b311](https://github.com/sislelabs/kuso/commit/bf2b3114418d1463742c992a4720dc2eb9dc7ce0))
- Fix(crons): refuse service crons on the project cron update route ([0a03f30](https://github.com/sislelabs/kuso/commit/0a03f30d98669cb4698ad5eb953e93959f9f4bd5))
- Fix(builds): scope rollback and cancel to the caller's project ([b1a88f0](https://github.com/sislelabs/kuso/commit/b1a88f00aeef0de89f462713d70df397c093a817))
- Fix(projects): refuse system and foreign namespaces on project create ([aa1faae](https://github.com/sislelabs/kuso/commit/aa1faaeb190b38a00d463dbfb574accffe237eb4))
- Fix(api): strip release manifest and managedFields from CR responses ([93c2fea](https://github.com/sislelabs/kuso/commit/93c2fea77251c5a51b81a2a511f9e4e60fe244dc))
- Fix(addons): only adopt external Secrets labelled for the addon ([8c0cac0](https://github.com/sislelabs/kuso/commit/8c0cac066035efc61478dfa9e1abee72f5020ce5))
- Fix(backups): retry the control-plane backup too ([1b7492f](https://github.com/sislelabs/kuso/commit/1b7492f2775ac2afaad3c76048f2a746e1271ef8))

### 👷 CI
- Ci: pin pnpm version for the web job ([0c17fc5](https://github.com/sislelabs/kuso/commit/0c17fc5b5faf44ac58959478d4b9575f825ac9ab))

### 🧪 Tests
- Test(addons): check Delete drops an instance clone's database ([33ad085](https://github.com/sislelabs/kuso/commit/33ad08569e436b3a4762e724638ecad316d11b29))
- Test(projects): seed a sibling env in the resumed env-delete test ([e3e4264](https://github.com/sislelabs/kuso/commit/e3e42641a594117037815899503305f4eb60af10))
- Test(addons): fail when refresh leaves a project addon after the clone ([3e639d4](https://github.com/sislelabs/kuso/commit/3e639d46fbae6dd17bda5fd02e07b06de5a05259))
- Test(previewdb): pin the source-to-clone conn pairing map ([861fee4](https://github.com/sislelabs/kuso/commit/861fee4dd9387b3bf68b69052be7d3696875df3f))
- Test(db,metrics): make stateful tests re-runnable ([200dfe0](https://github.com/sislelabs/kuso/commit/200dfe0001d185043fe9450fc4662357b9826858))
- Test(alerts): truncate backdated stamp to Postgres precision ([80a8883](https://github.com/sislelabs/kuso/commit/80a88834a70de597cdbd382da439771e93616a46))

## [0.26.6] — 2026-09-23

### 🐛 Bug Fixes
- Fix(backups): stop re-alerting on every restart, retry failed runs ([fc2e095](https://github.com/sislelabs/kuso/commit/fc2e0952042da9380ddcabffae840ae3f5ccc141))

## [0.26.5] — 2026-09-23

### 🐛 Bug Fixes
- Fix(backups): stream s3 addon backups with rclone instead of staging on disk ([3162640](https://github.com/sislelabs/kuso/commit/3162640d9fdf445ecdd7931c5de2fa62dcb3ef31))

## [0.26.4] — 2026-09-23

### 🐛 Bug Fixes
- Fix(addons): label the s3 init hook pod so NetworkPolicy admits it ([66d0705](https://github.com/sislelabs/kuso/commit/66d070540152afec95f30d0b600e81c221b0b6b0))

## [0.26.3] — 2026-09-23

### 🐛 Bug Fixes
- Fix(health): never flag the control-plane DB credential as an orphan ([1e68000](https://github.com/sislelabs/kuso/commit/1e680004b59f331b7dbb08808b01a26134f105e2))

## [0.26.2] — 2026-09-23

### 🐛 Bug Fixes
- Fix(addons): stop deletion leaking databases and conn secrets ([d86e609](https://github.com/sislelabs/kuso/commit/d86e60966c9edfa9b840ca7e28702c5d72c3934e))

## [0.26.1] — 2026-09-22

### 🐛 Bug Fixes
- Fix(netpol): target the project's workload namespace, not the release ns ([a81777b](https://github.com/sislelabs/kuso/commit/a81777bff555bf50e285d4aba57e8e0ca43c41ed))

## [0.26.0] — 2026-09-22

### 🐛 Bug Fixes
- Fix(ui): report real disk usage and real DB stats instead of constants ([0baf309](https://github.com/sislelabs/kuso/commit/0baf309f89d3353331f7031d6e816a4396e1fa45))
- Fix(netpol): restore project reconcile broken by a chomped newline ([8220814](https://github.com/sislelabs/kuso/commit/82208140d672df5bbe68bfa4a9336bacdc60775a))
- Fix(backups): match the pg client major to the server so dumps restore ([375efc6](https://github.com/sislelabs/kuso/commit/375efc686dd4f3f8aca42913e5811b0f15e1596a))
- Fix(backups): back up every logical DB, propagate the S3 secret, stop false failures ([f9f5229](https://github.com/sislelabs/kuso/commit/f9f52297a859c3a2661de9fc301f7020030b52b0))
- Fix(builds): stop builds starving the control plane ([fa79bf7](https://github.com/sislelabs/kuso/commit/fa79bf76d2b6283e006faa2b82d369f3a9026917))

## [0.25.30] — 2026-09-03

### 🐛 Bug Fixes
- Fix(envs): refuse an env GROUP name in DeleteEnvironment instead of reporting success ([1bb70a6](https://github.com/sislelabs/kuso/commit/1bb70a6976a639bc4a71e62e890fb17edc76af49))

## [0.25.29] — 2026-09-03

### 🐛 Bug Fixes
- Fix(previews): key the addon clone swap off the true source, not the clone name ([16bf9cc](https://github.com/sislelabs/kuso/commit/16bf9cc6eaa40ca72437a555dd969f27107fa0fc))

## [0.25.28] — 2026-09-02

### ✨ Features
- Feat(cli): kuso version also prints the server's version ([b5f98c6](https://github.com/sislelabs/kuso/commit/b5f98c63df39ab6cda001e30e04df4f921a7397c))

### 🐛 Bug Fixes
- Fix(addon): pooler accepts 1000 client connections, not 200 ([f20ecac](https://github.com/sislelabs/kuso/commit/f20ecacc6ca0c6ce6f37083555a43606c4ca0ad7))

## [0.25.27] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addons): env refresh keeps the env's envFrom order ([5142e29](https://github.com/sislelabs/kuso/commit/5142e290ac5ef500649bf308b058e8720b78dd36))

## [0.25.26] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): external-backend pooler pods get public egress ([57498fc](https://github.com/sislelabs/kuso/commit/57498fc10bb19d4719b8da9aa11cbf109ff36b7e))

## [0.25.25] — 2026-09-02

### 🐛 Bug Fixes
- Fix(backup): make postgres restore survive a newer pg_dump than the server ([312239c](https://github.com/sislelabs/kuso/commit/312239c8ce33812035414a4251ed4d653612cafe))

## [0.25.24] — 2026-09-02

### 🐛 Bug Fixes
- Fix(backuphealth): read control-plane success from the CronJob, not GC'd Jobs ([26b2256](https://github.com/sislelabs/kuso/commit/26b2256f68612e58bcfbfa050cfdd94720c752ab))

## [0.25.23] — 2026-09-02

### 🐛 Bug Fixes
- Fix(backup): move control-plane backup to 23:00 UTC ([082cea2](https://github.com/sislelabs/kuso/commit/082cea2ca300a49d7ec7d1c1c3f17d4c03c8c1b3))
- Fix(backuphealth): size the control-plane stale window for a daily cadence ([9fbd79f](https://github.com/sislelabs/kuso/commit/9fbd79fa3b87272c4641306e4e5705b5e4bc66f9))
- Fix(backup): control-plane backup daily, re-key retention slots ([8f10b6a](https://github.com/sislelabs/kuso/commit/8f10b6a5cb4713c7083b34b673f86c8d7a89403d))

## [0.25.22] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): pooler config changes roll the PgBouncer pod ([2e057b8](https://github.com/sislelabs/kuso/commit/2e057b8d566f4ae34d47ecb984e544d4ddcc9696))

## [0.25.21] — 2026-09-02

### ✨ Features
- Feat(addon): pooler.poolSize caps PgBouncer's backend pool ([5134a9a](https://github.com/sislelabs/kuso/commit/5134a9a944d9ba797be178c217ee266a81b89cd9))

### 🐛 Bug Fixes
- Fix(cli): shared-secret unset reports the services it unsubscribed ([accedc0](https://github.com/sislelabs/kuso/commit/accedc06791a5ccadaa5c15edf3fd63a291cee1f))

## [0.25.20] — 2026-09-02

### 🐛 Bug Fixes
- Fix(env): propagation restores an environment's own addon clones ([355a439](https://github.com/sislelabs/kuso/commit/355a439bbcbf584de4c535aacb65ef71ec6ad555))

## [0.25.19] — 2026-09-02

### 🐛 Bug Fixes
- Fix(backup): pull the :latest backup image on every run ([dc2d80b](https://github.com/sislelabs/kuso/commit/dc2d80b32c8ec20ae8c74653b76375a5aa7fa753))

## [0.25.18] — 2026-09-02

### 🐛 Bug Fixes
- Fix(env): an environment's own addon clones always mount last ([28bd71c](https://github.com/sislelabs/kuso/commit/28bd71cb9fd0f9d564a381c8f8fd83e0cad91b2d))

### 🧪 Tests
- Test(env): pin clone-last ordering at the propagation layer ([401f0db](https://github.com/sislelabs/kuso/commit/401f0dbdd0c66a217fc057885d5eaca4bde11918))

## [0.25.17] — 2026-09-02

### 🐛 Bug Fixes
- Fix(health): wire the registry probe into the scanner that serves the report ([cf67012](https://github.com/sislelabs/kuso/commit/cf67012a85b0f80950083c1333d56f8d80a64cb3))

## [0.25.16] — 2026-09-02

### ✨ Features
- Feat(health): flag environments whose image is gone from the registry ([4b3e7b7](https://github.com/sislelabs/kuso/commit/4b3e7b784507c5969410018178dfa110f79add0a))

### 🧪 Tests
- Test(builds): pin that the image sweep protects staging env images ([89140d8](https://github.com/sislelabs/kuso/commit/89140d879c7ef052150e376065f70befc483b6fa))

## [0.25.15] — 2026-09-02

### 🐛 Bug Fixes
- Fix(env): wait-for-addons is soft for app pods, strict for the release Job ([ff74149](https://github.com/sislelabs/kuso/commit/ff74149e1016b004f89614c942f67ead2ebc7efc))

## [0.25.14] — 2026-09-02

### ✨ Features
- Feat(cli): addon pods, and --set on resync-external ([e464a60](https://github.com/sislelabs/kuso/commit/e464a6068d6412ba9b74182af20c75b11bb64431))
- Feat(env): make per-environment overrides visible ([e71fb45](https://github.com/sislelabs/kuso/commit/e71fb450c3a5d97be4046f00e026ed8ac51da56e))

### 🐛 Bug Fixes
- Fix(env): wait for addons before starting the app container ([7f41fc9](https://github.com/sislelabs/kuso/commit/7f41fc91cd05bd8ff9c3617802b4e6bd88c7b960))
- Fix(shared-secret): unset no longer crashes subscribed services ([afbf0a1](https://github.com/sislelabs/kuso/commit/afbf0a19c72cc124352dcc865843f3405ba48efd))
- Fix(addon): clean up and rotate external credentials ([effc343](https://github.com/sislelabs/kuso/commit/effc343767ac3af7ce7a05b388d7b306a22f9a55))
- Fix(backup): ship pg_dump 18 so external Postgres backups run ([d94368b](https://github.com/sislelabs/kuso/commit/d94368b88d0fd510a0c2d8deb7162bd4527b80db))

## [0.25.13] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): subscribing an addon now mounts its conn secret ([44a0bf6](https://github.com/sislelabs/kuso/commit/44a0bf6ecd513e4eff2b3adc2f0c1a1fa9931d55))

## [0.25.12] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): publish DIRECT_URL for external addons ([f8664bb](https://github.com/sislelabs/kuso/commit/f8664bbde07edf23e0e7c54a73c5475284bdd3a6))

## [0.25.11] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): publish POOLER_* keys for external addons ([c0429ee](https://github.com/sislelabs/kuso/commit/c0429ee894721b6104d6f9ad3921d1b39f298c86))

## [0.25.10] — 2026-09-02

### 🐛 Bug Fixes
- Fix(env): resolve refs to env-scoped clones, and 400 unknown refs ([d138325](https://github.com/sislelabs/kuso/commit/d138325cd3e728ee16e9ee55b93dc2385cc24947))

## [0.25.9] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): re-assert a preview env's own clone conn ([2f0f4f9](https://github.com/sislelabs/kuso/commit/2f0f4f90a02a32717eb242465353f266aa75346d))

## [0.25.8] — 2026-09-02

### ✨ Features
- Feat(addon): expose the pods backing an addon ([3a02231](https://github.com/sislelabs/kuso/commit/3a02231120999fe7b0a1736aaad8485b9398ab41))

## [0.25.7] — 2026-09-02

### ✨ Features
- Feat(addon): make external addons behave like external addons ([680cf1a](https://github.com/sislelabs/kuso/commit/680cf1af332272ada59cd158dddaa2dfefbe336b))

## [0.25.6] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): plumb pooler externalBackend/host/port end to end ([4177a3c](https://github.com/sislelabs/kuso/commit/4177a3c73bd0902180987889c55735ae6362fc60))

## [0.25.5] — 2026-09-02

### 🐛 Bug Fixes
- Fix(addon): carry externalCredentials through the wire mapping ([8630720](https://github.com/sislelabs/kuso/commit/863072078a9e1f9bec01daaa1543583ce5f79883))

## [0.25.4] — 2026-09-02

### ✨ Features
- Feat(addon): create the external Secret instead of requiring one ([9fc95e3](https://github.com/sislelabs/kuso/commit/9fc95e33781eec08c711a0eda1b01c6bc125c216))

## [0.25.3] — 2026-09-02

### ✨ Features
- Feat(addon): let the postgres pooler front an external database ([245a0ac](https://github.com/sislelabs/kuso/commit/245a0ac803a8aeeccc29b746ab4d9f182a8f788a))

## [0.25.2] — 2026-09-01

### 🐛 Bug Fixes
- Fix(backup): stop the API dropping spec.backup.bucket ([1306118](https://github.com/sislelabs/kuso/commit/1306118c3ca8ecd1f873df091f33e15707cbbbd2))

## [0.25.1] — 2026-09-01

### 🐛 Bug Fixes
- Fix(backup): make addon backups actually reach the DB and S3, add per-addon bucket ([c755f71](https://github.com/sislelabs/kuso/commit/c755f710fae27852e0a4509c94a92700acab25a4))

## [0.25.0] — 2026-08-27

### Other
- Merge: platform review fixes (3 criticals + 6 highs) ([c8b4192](https://github.com/sislelabs/kuso/commit/c8b4192a905629348810ea45cdfefc85baa3a320))

### ✨ Features
- Feat: prune archived build records in the daily janitor ([633f54c](https://github.com/sislelabs/kuso/commit/633f54c5c9e694356986e7f68205be8dffaec9ba))

### 🐛 Bug Fixes
- Fix: propagate image on redeploy, clamp label values, gate cron promotion ([d342150](https://github.com/sislelabs/kuso/commit/d342150c9bec2c2f30a931bee7ff908bb3364d56))
- Fix: stop KusoRun leaking production env values and credentials to viewers ([53274fe](https://github.com/sislelabs/kuso/commit/53274fed1bd90786fe3d77c8e53988fa8102e14c))
- Fix: stop the preview env literal dropping ten service-derived fields ([73b8d14](https://github.com/sislelabs/kuso/commit/73b8d148382b5233811d1c5df0173d050eef32ec))
- Fix: contain panics in the remaining background loops ([f772682](https://github.com/sislelabs/kuso/commit/f772682a02311407db8d704f9c8543a6ace109e3))
- Fix: count direct instance admins in the bootstrap promotion gate ([bf4ab43](https://github.com/sislelabs/kuso/commit/bf4ab4384f1784d6aa97f2f756a985b353b83e55))
- Fix: stop the image sweep untagging live images in other namespaces ([421062f](https://github.com/sislelabs/kuso/commit/421062fc8f3eb82691643aa76a7a2543927278fd))
- Fix: never mark a build succeeded when the release gate did not run ([c0070ab](https://github.com/sislelabs/kuso/commit/c0070ab038dc6ea41a4d6622c059851b80d66c38))
- Fix: stop addon refresh repointing scoped envs at the production database ([97c9b74](https://github.com/sislelabs/kuso/commit/97c9b744ba1c57af152eccac739ef1ea42c31f2d))

## [0.24.1] — 2026-08-24

### 🐛 Bug Fixes
- Fix: clear env-CR literals that shadow a managed secret value ([4b99242](https://github.com/sislelabs/kuso/commit/4b992421ba5c1a1d27da93880ad63241e0fa060d))

## [0.24.0] — 2026-08-24

### ✨ Features
- Feat: show addon-supplied env vars in the Variables tab ([e00b38a](https://github.com/sislelabs/kuso/commit/e00b38a13572ad4cc1411c0727f34b24d43b53d3))

## [0.23.5] — 2026-08-24

### 🐛 Bug Fixes
- Fix: load env values up front so every var row is editable ([1ce8e75](https://github.com/sislelabs/kuso/commit/1ce8e75bae4704f7759496ff95dac0e53742e40e))

## [0.23.4] — 2026-08-24

### 🐛 Bug Fixes
- Fix: let secret-backed env vars be rotated and renamed ([1f14db8](https://github.com/sislelabs/kuso/commit/1f14db8a462880f0259a0f6a8f67f26f8f2b99ba))

## [0.23.3] — 2026-08-24

### 🐛 Bug Fixes
- Fix: stop baking credential-looking literals into published images ([e7618d4](https://github.com/sislelabs/kuso/commit/e7618d4f5a532886232425b230b450d0ceece1bc))

## [0.23.2] — 2026-08-22

### 🐛 Bug Fixes
- Fix: add a root .dockerignore so make ship stops failing on node_modules ([a207b48](https://github.com/sislelabs/kuso/commit/a207b48995f2a2291942979c151ba572eecf884c))
- Fix: let the logs panel scroll back to the start of the archive ([0e13968](https://github.com/sislelabs/kuso/commit/0e1396895ff86e591d52265a93efc8271f31cf39))
- Fix: make the 7d/30d range pickers actually query 7d/30d ([781740d](https://github.com/sislelabs/kuso/commit/781740d01df011a1dc9c7934a1289c45be9d8bca))
- Fix: close cross-project log reads, CSRF bypass, and add a CI test gate ([28af5f1](https://github.com/sislelabs/kuso/commit/28af5f14e9d5518be122086145a60acb69913acf))

## [0.23.1] — 2026-08-19

### ✨ Features
- Feat(builds): wire Spec.BuildArgs into dockerfile + nixpacks as the non-secret build-time channel ([ccf73dd](https://github.com/sislelabs/kuso/commit/ccf73dd979284cfb8f768ee3ccec88cbcacd305a))

### 📝 Docs
- Docs(skill): teach the build-time secret model, buildArgs, service state, and the JSON error envelope ([6c0f67c](https://github.com/sislelabs/kuso/commit/6c0f67c331a0a136c62ca0e20517b781abaa705b))

## [0.23.0] — 2026-08-19

### Other
- Ops(deploy): scope server RBAC to managed namespaces, harden control-plane backup ([6a55095](https://github.com/sislelabs/kuso/commit/6a5509560aa3ef486dbe009273210a57681e6dd6))

### ✨ Features
- Feat(mcp): credentials-file fallback, larger error bodies, envelope-aware errors; docs: skill accuracy ([f8614d2](https://github.com/sislelabs/kuso/commit/f8614d25f670e080ccb4f4b8c1c4f50cc114bc67))
- Feat(cli): friendly unconfigured-state error, uniform error handling, full service alias, discovery-based destructive guards ([7f270c3](https://github.com/sislelabs/kuso/commit/7f270c3c387c1281951659ba482035bad63aa713))
- Feat(web): inline form validation, shared loading/empty states, light-mode palette, service-state badges ([ffee49f](https://github.com/sislelabs/kuso/commit/ffee49fc618d2fe0a9071cc2fcd1603b00e1bb6f))
- Feat(perf,ux): batched dashboard endpoint, informer-cached reads, JSON error envelope, service-state rollup ([abcfe6d](https://github.com/sislelabs/kuso/commit/abcfe6df61d037c6e53d11d87bb0eb83f2335f2c))

### 🐛 Bug Fixes
- Fix(resilience): per-loop liveness heartbeat, backup integrity, safe terminal states ([60e4318](https://github.com/sislelabs/kuso/commit/60e431807e1eacbf500c522c01c90d965b2a2bc7))
- Fix(security): close cross-tenant IDOR, secret leaks, SSRF, and auth gaps ([97baff5](https://github.com/sislelabs/kuso/commit/97baff562d0b4b8cfccdfbbfb626d36ff114681a))

### 🧪 Tests
- Test(server): cover KUSO_LOG_LEVEL parsing ([6eba999](https://github.com/sislelabs/kuso/commit/6eba999ba20a14366b0695652bfd2354fd9dc138))

## [0.22.21] — 2026-08-17

### 🐛 Bug Fixes
- Fix(security)/fix(cli)/fix(mcp)/fix(web)/feat(resilience): platform-review remediation batch ([8291111](https://github.com/sislelabs/kuso/commit/829111156375eceb055211168fda53fe314cd50e))

## [0.22.20] — 2026-08-17

### 🐛 Bug Fixes
- Fix(security)/feat(ops): editor secret-leak fixes + audit trails + ops hardening ([5941e2e](https://github.com/sislelabs/kuso/commit/5941e2e6d6d7b09cf3ca0e526716611a6c3087e5))

## [0.22.19] — 2026-08-17

### ✨ Features
- Feat(builds): atomic same-repo promotion + security hardening batch ([15ec203](https://github.com/sislelabs/kuso/commit/15ec203b1401b1d170c4170b57068905c3257976))

## [0.22.18] — 2026-08-12

### 🐛 Bug Fixes
- Fix(env-groups): clones no longer inherit custom domains or an ambiguous displayName ([8ad1645](https://github.com/sislelabs/kuso/commit/8ad164519927f6317dc59914f3fb2ea6744dde9c))

## [0.22.17] — 2026-08-12

### 🐛 Bug Fixes
- Fix: platform-wide security + data-safety fixes from full adversarial review ([06972e2](https://github.com/sislelabs/kuso/commit/06972e2d1bd980fe2d1e12a48e1d601b8b770cf0))

## [0.22.16] — 2026-08-11

### 🐛 Bug Fixes
- Fix(security): repo-URL deploy-token credentials no longer leak to non-admins ([9cc53ad](https://github.com/sislelabs/kuso/commit/9cc53ad18a66d9627d1acb385e39bbb41f31459d))

## [0.22.15] — 2026-08-09

### ✨ Features
- Feat(auth): per-request permission resolution + instance editors can create projects ([b76f5c8](https://github.com/sislelabs/kuso/commit/b76f5c8902e3b0dadaaf83b8ed529212b5dbe16f))

### 🐛 Bug Fixes
- Fix(auth): tenancy edits no longer kill member sessions ([6c96a3a](https://github.com/sislelabs/kuso/commit/6c96a3a102965dc5c9b29a28dbaf8992f05cc9b8))

## [0.22.14] — 2026-08-04

### 🐛 Bug Fixes
- Fix(canvas): non-prod tabs lost all service nodes + preview clones didn't replace bases ([1ce65a8](https://github.com/sislelabs/kuso/commit/1ce65a8dccc2fa2a7bef857e74fc8050366bf11b))

## [0.22.13] — 2026-08-02

### ✨ Features
- Feat(builds): show queue position on queued builds ([f06204a](https://github.com/sislelabs/kuso/commit/f06204aa8ac3599439e5b40e64e0cf70cbf97911))

## [0.22.12] — 2026-08-01

### ✨ Features
- Feat(notify): per-project notification mute ([ca0044d](https://github.com/sislelabs/kuso/commit/ca0044dba5915dfd23511549f8b4a77e6b322723))

### 🐛 Bug Fixes
- Fix(env): mount <svc>-secrets on env CRs so unified env writes reach pods ([b96ab83](https://github.com/sislelabs/kuso/commit/b96ab83460aafb63a8ba4d13ad3a12951399f2e8))

## [0.22.11] — 2026-08-01

### 🐛 Bug Fixes
- Fix(namespaces): stamp project namespaces PSA baseline, not restricted ([30731a7](https://github.com/sislelabs/kuso/commit/30731a7c8710dfe8d5b7620e6fb17e990612e374))

## [0.22.10] — 2026-08-01

### 🐛 Bug Fixes
- Fix(rbac): let kuso-server bind the managed-ns ClusterRole in new namespaces ([ab86cac](https://github.com/sislelabs/kuso/commit/ab86cacbc7bb5620aaf934e43020550b345cefd1))

## [0.22.9] — 2026-08-01

### 🐛 Bug Fixes
- Fix(projects): stop custom-namespace projects churning + un-deletable ([48a04e9](https://github.com/sislelabs/kuso/commit/48a04e9484f5ce9047d570c40be6e2fc0fa3302c))

## [0.22.8] — 2026-08-01

### 🐛 Bug Fixes
- Fix(nav): hide the Cluster nodes pill from non-admins ([e793407](https://github.com/sislelabs/kuso/commit/e79340733f0618733d43d886a178b2c4e2f67e56))

## [0.22.7] — 2026-08-01

### 🐛 Bug Fixes
- Fix(settings): gate Cluster nodes behind admin like the server does ([a8b90de](https://github.com/sislelabs/kuso/commit/a8b90de1b155f8241df7569aa38bff165f43d7c6))
- Fix(auth): log in by email, and actually auto-login after invite redeem ([5fb7194](https://github.com/sislelabs/kuso/commit/5fb719421c1aea1bdf0bbef505571cafc12e6ed3))

## [0.22.6] — 2026-08-01

### ✨ Features
- Feat(web): GitLab repo support in the service Source settings ([5a22cd4](https://github.com/sislelabs/kuso/commit/5a22cd49e067253cf177ee96bba240865bd6c90e))
- Feat(cli): connect a service to a GitLab repo + token ([cb6837c](https://github.com/sislelabs/kuso/commit/cb6837c56eb2763d745e8688b044e4ebb23ba51f))
- Feat(gitlab): build services from private GitLab repos (server) ([cf8d2db](https://github.com/sislelabs/kuso/commit/cf8d2db84fae52c9ef49cc0938bd6f3c6e37ef93))

## [0.22.5] — 2026-07-31

### 🐛 Bug Fixes
- Fix(env): keep env-scoped addon clone conns on subscription filter; CLI unset via DELETE ([6239dd2](https://github.com/sislelabs/kuso/commit/6239dd2662d88b192fc67e27c246169841add07f))

## [0.22.4] — 2026-07-31

### Other
- Merge: one secret primitive — unified env value model + reveal ([48574ca](https://github.com/sislelabs/kuso/commit/48574ca146dfde6a0e6490a7864c16349ef3342f))

### ✨ Features
- Feat(web): one secret primitive — remove secret toggle, unify save, reveal ([fc095e6](https://github.com/sislelabs/kuso/commit/fc095e684e221d74543d984f8f39d036899fae75))
- Feat(cli): one secret primitive — env list --reveal + unified auto write ([750e65b](https://github.com/sislelabs/kuso/commit/750e65b271583cde74ee0e35317cd59bd7d10e0c))
- Feat(env): one secret primitive — unified write (auto storage) + reveal ([5dfd5af](https://github.com/sislelabs/kuso/commit/5dfd5affb30d2eef7ae219aeeccbfce9993a9bf0))

## [0.22.3] — 2026-07-30

### Other
- Deploy: add neutral review-host ingress (review.example.com → kuso-server) ([818fa23](https://github.com/sislelabs/kuso/commit/818fa2396a45b8a08fe10bebb85e2ffdb77848cb))

### 🐛 Bug Fixes
- Fix(previews): correct the reviewer PR comment — real version, no fake preview, no ops-domain leak ([b0e35e6](https://github.com/sislelabs/kuso/commit/b0e35e681efa3a8b5cc0e7f10a19ba4036a46e99))

## [0.22.2] — 2026-07-29

### 🐛 Bug Fixes
- Fix(netpol): remove registry-ingress policy — it breaks kubelet pulls under kube-router ([1c462f6](https://github.com/sislelabs/kuso/commit/1c462f6440569abe26767eea7a69ea1d12c01024))

## [0.22.1] — 2026-07-29

### 🐛 Bug Fixes
- Fix(netpol): allow kuso-buildkitd ingress to the registry ([6660541](https://github.com/sislelabs/kuso/commit/66605410977a5ff956fe73923b2762838174dca2))
- Fix(namespaces): retry the kuso-server RoleBinding stamp on transient failure ([af1bfcd](https://github.com/sislelabs/kuso/commit/af1bfcd9a50a7e9b355436a28994376eac612944))

### 🧪 Tests
- Test(netpol): guard that registry ingress allows kuso-buildkitd ([1f33bfb](https://github.com/sislelabs/kuso/commit/1f33bfbe13558a5db86f86cfb54e1dbb051596a0))

## [0.22.0] — 2026-07-29

### Other
- Merge: adversarial-review remediation (3 CRIT + 9 HIGH + 9 MED) ([67db39e](https://github.com/sislelabs/kuso/commit/67db39e14e5a9abb68474ede421b685be509783e))

### 🐛 Bug Fixes
- Fix(crons,scaledown): http-cron suspend, finalizer sweep, optional secretRef, deadline, in-flight guard ([e6cd6c2](https://github.com/sislelabs/kuso/commit/e6cd6c223d39a4090cdb72483b4b64c9dca5652c))
- Fix: import secret-ref rewrite, empty-branch promotion, SSRF/timeout nits, tlsSecret omitempty ([79c4b18](https://github.com/sislelabs/kuso/commit/79c4b189e6d69a4a2028f393249fd6931204088f))
- Fix(updater,db): upgrade-path rollback, migration lock, CRD dry-run, minServer ([e089cb3](https://github.com/sislelabs/kuso/commit/e089cb3ed655814ac2268392aa3b15de5484fa86))
- Fix(web): error boundaries, modal focus trap, real diffs, silent-mutation toasts ([3670e98](https://github.com/sislelabs/kuso/commit/3670e989f16cef6bf42a78243355a9c84ae0c9f7))
- Fix(delete): reclaim secrets and PVCs so recreated resources don't inherit data ([34fa11e](https://github.com/sislelabs/kuso/commit/34fa11edf2f589bc569084543e47e3d0edd14f8f))
- Fix(sleep): repair idle detection, replica restore, and excludePaths routing ([5edabd1](https://github.com/sislelabs/kuso/commit/5edabd10ba20ce4e8a1d973bfea3da39c2bf330a))
- Fix(builds): keep production secrets out of preview builds; scope gh tokens ([e0623f4](https://github.com/sislelabs/kuso/commit/e0623f4d27d275841fe23f1c0fa5d65c1cefa6a4))
- Fix(projects): isolate new projects in their own namespace by default ([d9acda3](https://github.com/sislelabs/kuso/commit/d9acda3f28a9834fe9e58b5efdbc6a9c8728c451))
- Fix(mcp,compose): confirm gates, log-injection fencing, import fidelity ([cb5471f](https://github.com/sislelabs/kuso/commit/cb5471f4b9c5002b3ef71e6ebf304f2798840a05))
- Fix(crons): validate onFailure secretRef ownership ([506a157](https://github.com/sislelabs/kuso/commit/506a157634627a40b8e6a20eafff44193d8acc03))
- Fix(sql-browser): close COPY TO PROGRAM RCE on addon Postgres ([f74bd53](https://github.com/sislelabs/kuso/commit/f74bd53cbe1c75e5b02cfdbacf2f56787a507111))
- Fix(netpol): lock down the in-cluster registry to build pods only ([6b40cf8](https://github.com/sislelabs/kuso/commit/6b40cf887fe7c69c0b551330238d913eafc6e22c))
- Fix(rbac): stop custom roles forging instance-admin permissions ([4401a2b](https://github.com/sislelabs/kuso/commit/4401a2b830b39953aea8516c808023c0867c6e0e))
- Fix(cli): confirmDestructive fails closed in non-interactive contexts ([2156dae](https://github.com/sislelabs/kuso/commit/2156daef1f4d9d29e4f8d7774d08461ed3cc408e))

## [0.21.15] — 2026-07-26

### 🐛 Bug Fixes
- Fix(cli): add `cron edit-service` — service crons had no edit path ([71e61a1](https://github.com/sislelabs/kuso/commit/71e61a1744e9988f15dba3c9b294c5a13d004bb4))

## [0.21.14] — 2026-07-26

### ✨ Features
- Feat(crons): pinImage opt-out + protect cron images from the sweep ([5ab7642](https://github.com/sislelabs/kuso/commit/5ab7642817f51bae71062f2daafb10d67e28cf60))

### 🐛 Bug Fixes
- Fix(runs): stop managed-secret placeholders shadowing the real secret ([b01c5f8](https://github.com/sislelabs/kuso/commit/b01c5f81e712ae0662de5f63099928b5b0248c4b))

## [0.21.13] — 2026-07-26

### 🐛 Bug Fixes
- Fix(builds): match cron spec.service on both FQN and short name ([71bf10e](https://github.com/sislelabs/kuso/commit/71bf10e6d4c4b2fcdcaaca4852952416c7b48879))

## [0.21.12] — 2026-07-26

### 🐛 Bug Fixes
- Fix(builds): repoint crons at the new image on every deploy ([6359ed7](https://github.com/sislelabs/kuso/commit/6359ed7530a5247a9381a2f53ca66e27b00c0b8f))

## [0.21.11] — 2026-07-25

### 🐛 Bug Fixes
- Fix(cli): rollback env targeting, FTS docs, dead flags, paging ([7af8495](https://github.com/sislelabs/kuso/commit/7af849502e433aae19ff16bc977bfd90263ff622))

## [0.21.10] — 2026-07-25

### 🐛 Bug Fixes
- Fix(operator,cli): placement panic, cron alerting, -o table, empty images ([78c7d66](https://github.com/sislelabs/kuso/commit/78c7d66a8bdee976bc20d0168acc59c2fd7e6c38))

## [0.21.9] — 2026-07-25

### 🐛 Bug Fixes
- Fix(rbac): grant updater the RBAC it applies; stop shipping what it can't ([6535bb2](https://github.com/sislelabs/kuso/commit/6535bb2d14db1ecdf65def3302628bfbad9ea58b))

## [0.21.8] — 2026-07-25

### 🐛 Bug Fixes
- Fix(addons,projects): delete-exclude key, clone subscriptions, publicEnv propagation ([52fed6f](https://github.com/sislelabs/kuso/commit/52fed6f9b3c1511e4a51274043c623641160e9d8))
- Fix(redis-ha,rbac): sentinel readiness probe auth + updater RBAC gaps ([11361aa](https://github.com/sislelabs/kuso/commit/11361aa75ac260618c5730479fa98d89982e6452))

## [0.21.7] — 2026-07-25

### 🐛 Bug Fixes
- Fix(addons): stop a new addon's conn leaking into unsubscribed envs ([eba6a7d](https://github.com/sislelabs/kuso/commit/eba6a7d0cfdf12fad1cd6bda549b7b38bbde26a3))

## [0.21.6] — 2026-07-25

### 🐛 Bug Fixes
- Fix(platform): preview data leaks, env-literal drift, ref slugification ([ade5e98](https://github.com/sislelabs/kuso/commit/ade5e98808ea6da04278b99699fff2492b27301f))

## [0.21.5] — 2026-07-25

### 🐛 Bug Fixes
- Fix(canvas): filter services by env-group so clone services don't duplicate in prod ([f0ad352](https://github.com/sislelabs/kuso/commit/f0ad3529274dfc7467f770ae45ce4deaa364c484))

## [0.21.4] — 2026-07-25

### 🐛 Bug Fixes
- Fix(env-group): stamp service label on cloned service (prod-canvas duplicate) ([92a0144](https://github.com/sislelabs/kuso/commit/92a0144f52a40b6608af92bf37604c6297d9a95e))

## [0.21.3] — 2026-07-24

### 🐛 Bug Fixes
- Fix(instance-addon): grant role privileges on public schema (PG15+) ([db8a5f9](https://github.com/sislelabs/kuso/commit/db8a5f9bb3014311fd898e20b3af5310326b1b11))

## [0.21.2] — 2026-07-24

### 🐛 Bug Fixes
- Fix(env-group): clean up instance addon DB/role/secret on clone rollback + delete (review medium) ([8abd8fd](https://github.com/sislelabs/kuso/commit/8abd8fde557690d9d7c9036014a0f513cbda3b5f))
- Fix(env): restore spec.kind fallback in delete-guard (review low) ([a44f803](https://github.com/sislelabs/kuso/commit/a44f8031eb60d1a3e1007b12940ae7546d167e9d))
- Fix(env): stop treating env-group clones as production (spec.kind overload) ([799361b](https://github.com/sislelabs/kuso/commit/799361bf62fc3c26e034c8b51147d6031ff33109))
- Fix(env-group): clone provisions instance-shared addons (THE crash fix) ([a4ff482](https://github.com/sislelabs/kuso/commit/a4ff4824a2373a7452493d8d130f78c304f42624))

## [0.21.1] — 2026-07-23

### Other
- Merge: env-secret editor visibility + env-group clone secret fix ([8a0f92e](https://github.com/sislelabs/kuso/commit/8a0f92ebc7bb9dae36a49ce51ce9def5a513240d))

### ✨ Features
- Feat(env): CLI + web surface for managed-secret env vars ([aadf5ca](https://github.com/sislelabs/kuso/commit/aadf5ca5c4691759a611653e7f2215a65ff26b42))
- Feat(env): surface <service>-secrets keys as first-class env vars ([5652f99](https://github.com/sislelabs/kuso/commit/5652f99b134b251f44f175b92c157a57908fd5ed))

### 🐛 Bug Fixes
- Fix(env): release-review highs — clone secret survives churn + no silent delete ([1b721de](https://github.com/sislelabs/kuso/commit/1b721de7c2f2c54de604ea2458503333aaff5f96))
- Fix(env): enrich GET /env with managed-secret keys + nil-safe guard ([ef5c9cb](https://github.com/sislelabs/kuso/commit/ef5c9cb797a06411a75f61752383274435629556))
- Fix(env-group): clone carries the service's own managed secrets ([6f66741](https://github.com/sislelabs/kuso/commit/6f66741895c941b7b445661f196c0359a6e0952e))

### 📝 Docs
- Docs: design for surfacing <service>-secrets keys in env editor ([0829dd8](https://github.com/sislelabs/kuso/commit/0829dd8f318284ba75ab570086a6dd7ae6fb332c))

## [0.21.0] — 2026-07-23

### Other
- Merge: Openship-inspired features + 50-finding platform-review fixes ([f0c9c8c](https://github.com/sislelabs/kuso/commit/f0c9c8c35d3f478ac6996468ce7b90441be8a24e))

### ✨ Features
- Feat(addon): mysql restore env + web picker + docs ([71033bd](https://github.com/sislelabs/kuso/commit/71033bdc4d8e68a17f8f805020b51a4cec8590bd))
- Feat(addon): mysql validation/HA gating + backup CronJob + image tooling ([c748f63](https://github.com/sislelabs/kuso/commit/c748f6371c01c1d0830515cc7594a1fa567a86ae))
- Feat(addon): mysql kind chart template (statefulset/service/conn) ([1a2d0b5](https://github.com/sislelabs/kuso/commit/1a2d0b5e63606076f95203e28862b55d651b1c75))
- Feat(backup): mysql producer in registry ([e5d8068](https://github.com/sislelabs/kuso/commit/e5d8068595170ebb2230dcad3d34b95aaafa3088))
- Feat(snapshot): apiv1 wiring + docs for snapshotBeforeDeploy ([3c903f1](https://github.com/sislelabs/kuso/commit/3c903f184069150f4b0e11a304d12b8563a2c9b8))
- Feat(snapshot): concrete pre-deploy snapshotter + main.go wiring ([47a079d](https://github.com/sislelabs/kuso/commit/47a079dd33f80219664b8ac06ed8c4d41aa8f956))
- Feat(snapshot): record snapshot keys on release-failed build ([7d75074](https://github.com/sislelabs/kuso/commit/7d75074f9012766747ef4d587a5d069d496bb7ac))
- Feat(snapshot): Snapshotter seam + pre-deploy hook in build poller ([20db88d](https://github.com/sislelabs/kuso/commit/20db88d6461278edc028df58bce977c83b596a22))
- Feat(snapshot): propagate snapshotBeforeDeploy service->env ([efe6926](https://github.com/sislelabs/kuso/commit/efe6926878f8164373f9e478303df690b9b07b02))
- Feat(snapshot): add snapshotBeforeDeploy to service+env spec/CRD ([3ad0408](https://github.com/sislelabs/kuso/commit/3ad0408851f0d4ca599ff20e0c76a80724bfa4a6))
- Feat(backup): kind-aware restore via producer registry ([083f433](https://github.com/sislelabs/kuso/commit/083f43346d6199832f2d63eeec2c3c99993d4cb2))
- Feat(backup): mongodb backup CronJob branch + mongodb-tools/redis in image ([32d9b90](https://github.com/sislelabs/kuso/commit/32d9b90ff5e8046c3a8d03011bcbbc5c68856e92))
- Feat(backup): producer registry (postgres/redis/mongodb restore) ([a4baa66](https://github.com/sislelabs/kuso/commit/a4baa6633cd85e958de846f4339e9a34e9a79bbf))
- Feat(backup): verify sha256 manifest on restore, abort on mismatch ([9741912](https://github.com/sislelabs/kuso/commit/9741912b7f448a98d46ba7a6065ab9f1896b46a4))
- Feat(backup): write sha256 manifest beside pg/redis backups ([63435cc](https://github.com/sislelabs/kuso/commit/63435ccc82aef10e0083f1d1598daaa64df463d7))
- Feat(backup): manifest type + package for integrity metadata ([a8bd16e](https://github.com/sislelabs/kuso/commit/a8bd16ee0e27526ee668f02180fb12ccccb1b4ac))
- Feat(cli): add 'kuso api' raw passthrough command with --jq ([cbea812](https://github.com/sislelabs/kuso/commit/cbea81273e03d5c2ee0f3b9578e6a5d8be20a467))
- Feat(cli): body/path/method assembly for kuso api ([a47b005](https://github.com/sislelabs/kuso/commit/a47b005de0bad0bbf98c3e733778e2080381f5ae))
- Feat(cli): add KusoClient.Raw passthrough method ([d6c5fb7](https://github.com/sislelabs/kuso/commit/d6c5fb72308001a9ecf8591e38246d38ea4a7fac))

### 🐛 Bug Fixes
- Fix(backup): retention prune is best-effort under pipefail ([40f0b71](https://github.com/sislelabs/kuso/commit/40f0b71ddfc0d78ce56067b58d9483f21c39606c))
- Fix(backup): pg_dump --clean --if-exists so restore lands on a populated DB ([8298a93](https://github.com/sislelabs/kuso/commit/8298a937e6a0e09ba93ea84c36df46c2a4676fa0))
- Fix(projects): drift HPA-guard duplicate + project-name validation (P2/P3) ([e798917](https://github.com/sislelabs/kuso/commit/e79891709959d46899a5239bfe89c64ddcbcd2ac))
- Fix(web+cli+mcp): contract + safety bugs (P1/P2/P3) ([3581cd8](https://github.com/sislelabs/kuso/commit/3581cd831e302bf9de148f8ef8b3bc65eff6b4e2))
- Fix(reconcile+nodes): races and lifecycle state-machine gaps (P2/P3) ([9ea17e6](https://github.com/sislelabs/kuso/commit/9ea17e66437d91acc050430a06b23e49a5e412c2))
- Fix(operator): blast-radius + field-drop guards (P1/P2) ([6a4f221](https://github.com/sislelabs/kuso/commit/6a4f221f191e91a2fffa14e266f954e24408addb))
- Fix(security): authz gaps, SSRF, secret leaks, supply-chain (P1/P2/P3) ([09d64d3](https://github.com/sislelabs/kuso/commit/09d64d3e39181d905c356c2070092481b13043e0))
- Fix(backup): data-integrity hardening (7 P1 + S3 SSRF) ([77e83c5](https://github.com/sislelabs/kuso/commit/77e83c5744f27d4ae3e4b04bf72f3d3b2a930cc0))
- Fix(backup): exclude .manifest.json sidecars from backup list ([f2a699e](https://github.com/sislelabs/kuso/commit/f2a699e181751093dad1d83eda61865ce05f8db7))

### 📝 Docs
- Docs: deep multi-agent platform review (50 verified findings) ([5d53641](https://github.com/sislelabs/kuso/commit/5d53641886c6eee15f107c484315550cd7a1622c))
- Docs: implementation plans for pieces 4 (pre-deploy snapshot) + 5 (mysql kind) ([08afc62](https://github.com/sislelabs/kuso/commit/08afc628ec6f3237325959324462befb135722e1))
- Docs(backup): piece 3 rollout note (registry + mongodb) ([a663871](https://github.com/sislelabs/kuso/commit/a663871ce2c923953137cde0a27362d09cd4b6be))
- Docs: revise piece 3 (registry + mongodb, native dumps) + plan ([d345043](https://github.com/sislelabs/kuso/commit/d345043ea37c9f5c523baf12eb0bf432a430eb46))
- Docs(backup): manifest/verify rollout note (piece 2) ([93c7260](https://github.com/sislelabs/kuso/commit/93c72600976f25dd7d551916c006b0558ccc938f))
- Docs: implementation plan for backup manifest+verify (piece 2) ([0b09de8](https://github.com/sislelabs/kuso/commit/0b09de8479294c3488d7bd41f6fc5c272e9f9549))
- Docs(cli): document 'kuso api' raw passthrough in CLAUDE.md ([ae20e48](https://github.com/sislelabs/kuso/commit/ae20e4861c10deca2f2714effde49b6bbc31b642))
- Docs: implementation plan for kuso api passthrough (piece 1) ([51f99f2](https://github.com/sislelabs/kuso/commit/51f99f2da0ed412d8dd88ee5878d14f54fc59715))
- Docs: design for Openship-inspired improvements (5 pieces) ([1416c60](https://github.com/sislelabs/kuso/commit/1416c600425491f8b4b1e54c0924c5c6f6df475f))

## [0.20.2] — 2026-07-15

### Other
- DB browser: logical-database picker for multi-DB postgres addons ([713c5f6](https://github.com/sislelabs/kuso/commit/713c5f672c4d0531df4a411ea9ec4a87eb83a1c6))

## [0.20.1] — 2026-07-15

### Other
- Map tlsSecret through the AddDomain + create-service HTTP handlers ([3df5f70](https://github.com/sislelabs/kuso/commit/3df5f703cac20731069fbda591c7c4c50dad99a6))

## [0.20.0] — 2026-07-15

### Other
- Wildcard hosts with pre-provisioned certs (kills the per-tenant LE ceiling) ([5a00b12](https://github.com/sislelabs/kuso/commit/5a00b120b96d0f43361599d107634030e7b0013a))
- Branch-change propagation + platformApiEgress opt-in ([7010d1b](https://github.com/sislelabs/kuso/commit/7010d1b019a3f6b6eea61108cac9f8b73778761f))

## [0.19.1] — 2026-07-14

### 🐛 Bug Fixes
- Fix(operator): addon backup CronJobs degrade gracefully without S3 config ([0bcf53e](https://github.com/sislelabs/kuso/commit/0bcf53e3d8a0cdefdddf21c731d2037ace513ef8))

## [0.19.0] — 2026-07-14

### 🐛 Bug Fixes
- Fix: review round — regressions found by post-fix code review ([37e1639](https://github.com/sislelabs/kuso/commit/37e1639ac82a0e547dcabbb8331f54a0e851a285))
- Fix: platform review wave 2 — findings 9-12,17,18,30-36,39-43,47,48,51 ([24fffde](https://github.com/sislelabs/kuso/commit/24fffdeca52aa06d4e811c1ab82a2031670a2141))
- Fix: block control-plane secret injection via workload CRDs (finding 16) ([b9923ac](https://github.com/sislelabs/kuso/commit/b9923acf22b53045d27d4db9f8db159cf6c141e6))
- Fix: platform review wave 1 — findings 1-8,13-15,19-29,37,38,44-46,49-61 ([b3ab60c](https://github.com/sislelabs/kuso/commit/b3ab60cec610ad3f6969258a0a278737a58ba7fa))
- Fix(cli): sync addon --kind list with the chart (valkey, mongodb, rabbitmq) ([e6bc889](https://github.com/sislelabs/kuso/commit/e6bc88954e3f5d550f43491a0dfa0da3e628691b))

### 📝 Docs
- Docs(readme): rewrite the root README ([ff88910](https://github.com/sislelabs/kuso/commit/ff8891011626a3ac6a387e3cee390c6490bd197b))
- Docs: accuracy pass across docs/, sub-READMEs, and .claude/skills ([79c2d8b](https://github.com/sislelabs/kuso/commit/79c2d8bf3fd1c591a693736290862f02700b358c))
- Docs(skill): update kuso skill to v0.18.128 for operator agents ([fd50b7b](https://github.com/sislelabs/kuso/commit/fd50b7bc4079eef240564f18c7ac6ca210bab6e6))
- Docs(skill): clarify that push/merge to main auto-deploys ([ef92605](https://github.com/sislelabs/kuso/commit/ef92605d4c9db3b2d85580884e8c428b2c4b8edb))

## [0.18.128] — 2026-07-12

### 🐛 Bug Fixes
- Fix: close gaps found in adversarial review of the platform-review fixes ([7d5f700](https://github.com/sislelabs/kuso/commit/7d5f700d63b59d98e2ddbf7eacf7bb97715d4fa8))
- Fix: remaining platform-review findings (reliability, DX) ([cdd7811](https://github.com/sislelabs/kuso/commit/cdd7811f4e5e6c3b68fb1809d23a58ef39c2a1fa))
- Fix: platform-review findings (security, DX, scalability, UX) ([c57102e](https://github.com/sislelabs/kuso/commit/c57102e219fdfe9baf472399a458e97b3894e2db))
- Fix(builds): cancel builds for deleted/force-pushed refs instead of paging ([238ed88](https://github.com/sislelabs/kuso/commit/238ed8804480a9aaae25e8d28dec0e3ff1b07cf7))
- Fix(server): archived build records carry a real FinishedAt ([53ae4e4](https://github.com/sislelabs/kuso/commit/53ae4e401e933c058695e1478cdaed5d3741b341))

## [0.18.127] — 2026-07-09

### 🐛 Bug Fixes
- Fix: canvas latest-build badge survives the 24h build-CR retention sweep ([ed1e356](https://github.com/sislelabs/kuso/commit/ed1e3561056c5a2baafcfb6d8e4a7baf15114bd4))
- Fix(server): addon-event env refresh no longer re-leaks shared secrets ([1663bb7](https://github.com/sislelabs/kuso/commit/1663bb7d4c272a218eb420777c0be2562a152aa1))

## [0.18.126] — 2026-07-08

### ✨ Features
- Feat(web): show a cron's resolved runtime + add Sync image (#11) ([2964e30](https://github.com/sislelabs/kuso/commit/2964e30c171d4f0c169cb042e8b3ac1a175d7040))

## [0.18.125] — 2026-07-08

### ✨ Features
- Feat(web): TLS flip control on the addon Settings tab ([cf9733a](https://github.com/sislelabs/kuso/commit/cf9733abc71ba89051a1cf9de76117d006e3fba9))

### 🐛 Bug Fixes
- Fix(release): commit CHANGELOG.archive.md rotation with the version bump ([21a2554](https://github.com/sislelabs/kuso/commit/21a255457326092319181738a527e03ce3100525))

## [0.18.124] — 2026-07-07

### 🐛 Bug Fixes
- Fix(server): stop the image sweep bricking envs + stabilize envFromSecrets order ([dbb4060](https://github.com/sislelabs/kuso/commit/dbb4060e0f9489578bc50e7ac4c3168b2ff20263))

### 🧹 Chores
- Chore: changelog archive rotation from v0.18.123 ship ([9ff286c](https://github.com/sislelabs/kuso/commit/9ff286ca6747d19b25a5551ef6e1f51143be2ecc))

## [0.18.123] — 2026-07-07

### ✨ Features
- Feat: expose addon tls (postgres wire TLS) on the API, CLI, and kuso.yml ([b47a73d](https://github.com/sislelabs/kuso/commit/b47a73d352555aee5e425ebe285c2e16093b8665))
- Feat(server): ClickHouse data browser (read-only) for the SQL surface (#10) ([0e2e815](https://github.com/sislelabs/kuso/commit/0e2e8154f3550f5ae60866b45006252e85a1ecc2))
- Feat(server): SQL query runner supports clickhouse addons (#9) ([235e023](https://github.com/sislelabs/kuso/commit/235e0239cdcae4b627722aa3e4394d0e998c2a77))
- Feat(cli): kuso db connect support for clickhouse addons (#8) ([392f711](https://github.com/sislelabs/kuso/commit/392f711d45d2072009fb5cd8a09e69048648873b))

### 🐛 Bug Fixes
- Fix(server): preview DB clones carry spec.tls from the source addon ([1a62df7](https://github.com/sislelabs/kuso/commit/1a62df7f0f196146f16b123863dd038e7e380993))

## [0.18.122] — 2026-07-05

### Other
- Merge: CLI web-UI feature parity ([970fe39](https://github.com/sislelabs/kuso/commit/970fe3966431bffc94dd87b94e6e83bc637461bc))

### ✨ Features
- Feat(cli): add addon placement, sql browser, diagnostics, backup settings, github/user/invite/notif commands ([6b35aee](https://github.com/sislelabs/kuso/commit/6b35aee26fc4fbbe2dce26d1ad3bd1795f92950a))
- Feat(cli): instance-config pod-size CRUD, runpack list/delete, config reads ([ed0f395](https://github.com/sislelabs/kuso/commit/ed0f39589ddd9c9929ba7cb536beb67a8322cb1a))
- Feat(cli): kuso role CRUD + wire 'kuso get roles' ([15d7019](https://github.com/sislelabs/kuso/commit/15d70190192326f7a8d95aba7d11a05a3d29705a))

### 🐛 Bug Fixes
- Fix(security): close three access-control gaps + move CI to pre-push ([023aff5](https://github.com/sislelabs/kuso/commit/023aff5427ff59ca43d924bb94c11ba6cd88986f))
- Fix(registry-gc): set ttlSecondsAfterFinished so finished GC jobs self-reap ([464a5eb](https://github.com/sislelabs/kuso/commit/464a5eb42e6bb08cda69c107f556ace32fd85d03))

### 📝 Docs
- Docs: reflect CLI web-UI parity in CLAUDE.md + SKILL.md ([a0169f9](https://github.com/sislelabs/kuso/commit/a0169f916455bccb035ea8b22562f40d073cacef))
- Docs: spec for CLI web-UI parity ([b35fc60](https://github.com/sislelabs/kuso/commit/b35fc604df26bbe22232ed2a7422f916ed32b5bb))

### 🧹 Chores
- Chore: archive changelog for v0.18.121 ([5fde907](https://github.com/sislelabs/kuso/commit/5fde9075e3860dd31f493a29a993d33334a6f7f5))

## [0.18.121] — 2026-07-04

### 🐛 Bug Fixes
- Fix(web): render release-failed builds as RELEASE FAILED, not UNKNOWN ([8131804](https://github.com/sislelabs/kuso/commit/813180452776609292789cb14ac5c218af6008d8))

### 🧹 Chores
- Chore: archive changelog for v0.18.120 ([079b34c](https://github.com/sislelabs/kuso/commit/079b34c20613950ee0f9990f47a0c8b776e2c456))

## [0.18.120] — 2026-07-04

### ✨ Features
- Feat(github): build persistent envs on push to their tracked branch ([417ff69](https://github.com/sislelabs/kuso/commit/417ff69b1cb67d52fa46fb0650d777a73c2253f0))

### 🧹 Chores
- Chore: archive changelog for v0.18.119 ([8a65aa2](https://github.com/sislelabs/kuso/commit/8a65aa27fd4067d33e3a970c1cc4892912cd787a))

## [0.18.119] — 2026-07-04

### ✨ Features
- Feat(addons): direct on-demand backup download ([9c48d7d](https://github.com/sislelabs/kuso/commit/9c48d7d491a8aa886a9de9da44a30bbab02483d7))

## [0.18.118] — 2026-07-03

### Other
- Revert "fix(rbac): bundle managed-ns ClusterRole into crds.yaml so upgrades self-heal it" ([7578cdf](https://github.com/sislelabs/kuso/commit/7578cdfda11165fadf4aaddae47f87d11e1a5a4e))

### 🐛 Bug Fixes
- Fix(db): actionable error when pods/portforward RBAC is stale ([ed20945](https://github.com/sislelabs/kuso/commit/ed20945d9a89b42ea2d19272564ec84f430e9a9d))

## [0.18.117] — 2026-07-03

### Other
- Revert "fix(rbac): self-heal managed-ns ClusterRole on boot (pods/portforward drift)" ([da0e999](https://github.com/sislelabs/kuso/commit/da0e999757757f0e579ccbb55664a7349b55bb4e))

### 🐛 Bug Fixes
- Fix(rbac): bundle managed-ns ClusterRole into crds.yaml so upgrades self-heal it ([6d85611](https://github.com/sislelabs/kuso/commit/6d85611202f8b7f19b51e32253d4d63b9a1fd806))

### 🧪 Tests
- Test(crd): refresh kusoruns golden for valueFrom (revert collateral) ([ea8d066](https://github.com/sislelabs/kuso/commit/ea8d0669fa35389761fa5401cea6564377c7fdc1))

## [0.18.116] — 2026-07-03

### 🐛 Bug Fixes
- Fix(rbac): self-heal managed-ns ClusterRole on boot (pods/portforward drift) ([f024f58](https://github.com/sislelabs/kuso/commit/f024f58a037dfb70774d31a8f5a255a53bd74f01))
- Fix(run): carry ${{ }} env aliases into run pods (DATABASE_URI drop) ([3aea00b](https://github.com/sislelabs/kuso/commit/3aea00baa32d3850edf6fd47a6a01a751532a3ea))

### 📝 Docs
- Docs(skill): update kuso skill to v0.18.115 + correct secret-set guidance ([82fb981](https://github.com/sislelabs/kuso/commit/82fb98150f69f10e5783906fad21a7422f51f69c))

## [0.18.115] — 2026-07-03

### 🐛 Bug Fixes
- Fix(marketplace): unify icon glyphs — consistent stroke weight, centering, rounded joins ([2cd676a](https://github.com/sislelabs/kuso/commit/2cd676a559991405152b62a54bbf6e4c518901c0))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([6262481](https://github.com/sislelabs/kuso/commit/6262481d65c52d970125ea24bd4382c37c23bd63))

## [0.18.114] — 2026-07-03

### 🐛 Bug Fixes
- Fix(marketplace): stop caching stale icons (no-cache + cache-bust query) ([f7c5e78](https://github.com/sislelabs/kuso/commit/f7c5e782618df62de2d384d414e6dc76f793b5ad))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([bb04cec](https://github.com/sislelabs/kuso/commit/bb04cecb61efdac1bd6af91217c97a4b6f6354cb))

## [0.18.113] — 2026-07-03

### 🐛 Bug Fixes
- Fix(marketplace): public icon route, real theme tokens, move entry to create-project flow ([fac3a42](https://github.com/sislelabs/kuso/commit/fac3a422a72b3555a8d790b5b7d8faa46e8095af))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([add9e1d](https://github.com/sislelabs/kuso/commit/add9e1dbfc54aabc07780e53c2e1ecf2656d1003))

## [0.18.112] — 2026-07-03

### ✨ Features
- Feat(server): run the imagerelease watcher under the singleton leader gate ([02ea475](https://github.com/sislelabs/kuso/commit/02ea4759dd6b686319502c3a2bfa9cc3424014ae))
- Feat(marketplace): real brand-colored app icons instead of placeholder squares ([b666c98](https://github.com/sislelabs/kuso/commit/b666c988a4a409e287535a3181f3e891941e10ed))
- Feat(imagerelease): watcher runs release hook + promotes image for runtime=image ([115990f](https://github.com/sislelabs/kuso/commit/115990fa64148449844fb414a1f0f989f32a5059))
- Feat(service): withhold runtime=image image into pendingImage when a release hook exists ([38a53a0](https://github.com/sislelabs/kuso/commit/38a53a0e1dd9d93365b30dd0516f4e2f36577224))
- Feat(env): pendingImage field for withheld runtime=image release gating ([8bf626b](https://github.com/sislelabs/kuso/commit/8bf626b4e65343d58eecabf2df5853ea952d847b))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([138fd71](https://github.com/sislelabs/kuso/commit/138fd7130b93a9bce677ead256bc2c3214d995e0))
- Docs(plans): image-path release trigger implementation plan ([c4c3191](https://github.com/sislelabs/kuso/commit/c4c31916436a90f9c6ad0228bbb3511c12664282))
- Docs(specs): image-path release trigger design ([f27fd81](https://github.com/sislelabs/kuso/commit/f27fd813acef9181945bb6163a81dde4c4c8056f))

### 🧪 Tests
- Test(kube): refresh CRD golden for pendingImage (+ pre-existing env-spec drift) ([c9011d0](https://github.com/sislelabs/kuso/commit/c9011d0651f3ba9d0822e25f8e073901187fd23a))

## [0.18.111] — 2026-07-03

### 🐛 Bug Fixes
- Fix(service): copy Release hook onto first production env in AddService ([6c46e62](https://github.com/sislelabs/kuso/commit/6c46e627a123ba7927e07c2f9ddae3c3a8ed40d3))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([4e9e482](https://github.com/sislelabs/kuso/commit/4e9e482b2c9f7007177199493fb860ab4f0294f8))

## [0.18.110] — 2026-07-03

### 🐛 Bug Fixes
- Fix(marketplace): plausible needs a DB migration release hook ([5a822d3](https://github.com/sislelabs/kuso/commit/5a822d36389c50738b75ca66eaeb0a5aa5c4a5b5))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([82beec5](https://github.com/sislelabs/kuso/commit/82beec5be7928895b26d40609c66c83eb721f733))

## [0.18.109] — 2026-07-03

### 🐛 Bug Fixes
- Fix(addons): keep conn Secret on delete so re-add over a surviving PVC keeps the matching password ([974fca3](https://github.com/sislelabs/kuso/commit/974fca30ca2c4ba148eeb72a72357b972113fc05))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([357cfaa](https://github.com/sislelabs/kuso/commit/357cfaaea41c340b440d7cf9d32bcdea44a53438))

### 🧪 Tests
- Test(addons): assert conn Secret carries resource-policy=keep ([dd398e6](https://github.com/sislelabs/kuso/commit/dd398e6bc779065aebddf05d8425091ea7876319))

## [0.18.108] — 2026-07-03

### ✨ Features
- Feat(web): release-hook settings section + fix service-settings horizontal scroll ([e6ed287](https://github.com/sislelabs/kuso/commit/e6ed287d6cb9e9732bbd4e05cdb267d1c657db57))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([69fc675](https://github.com/sislelabs/kuso/commit/69fc6754d1dc5654febd85350cfd570a91735157))

## [0.18.107] — 2026-07-03

### 🐛 Bug Fixes
- Fix(marketplace): live-smoke template fixes + hex64 generator ([985f6a4](https://github.com/sislelabs/kuso/commit/985f6a46518b79cbe8ef9fd6678fcfc5b23aac8c))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([0ce819b](https://github.com/sislelabs/kuso/commit/0ce819b81b768b6fea387398f70d0e4b6355de8f))

## [0.18.106] — 2026-07-03

### ✨ Features
- Feat(web): surface per-service securityContext in settings ([08c0d37](https://github.com/sislelabs/kuso/commit/08c0d37521504d89e19fa61b3a9b30bab86885e4))
- Feat(spec): securityContext in kuso.yaml + apply wiring + uptime-kuma caps ([4662c9a](https://github.com/sislelabs/kuso/commit/4662c9a86f1bc8fabcb6e8cbe1d2198db4caa114))
- Feat(crd): securityContext schema on kusoservice + kusoenvironment ([487bbba](https://github.com/sislelabs/kuso/commit/487bbba2c727833983676d32a7a1bb3c0faedf09))
- Feat(chart): render opt-in container securityContext (caps.add + allowPrivilegeEscalation) ([4bb3482](https://github.com/sislelabs/kuso/commit/4bb3482ed9a553da2e18fd12021031a27d728d82))
- Feat(service): propagate SecurityContext service→env ([c734974](https://github.com/sislelabs/kuso/commit/c7349746b04e591110f472bf862f38befa598824))
- Feat(service): KusoSecurityContext type on service + env spec ([096ab42](https://github.com/sislelabs/kuso/commit/096ab42ecdfc5a0c405c0de03004fcb24dde227a))

### 🐛 Bug Fixes
- Fix(service): fire propagation on securityContext-only patch + drift indicator ([aec4edc](https://github.com/sislelabs/kuso/commit/aec4edc899c1de4a46d1bacf3ec34aeb04909383))
- Fix(cli): fetch-then-merge securityContext so a partial edit doesn't clobber the other field ([12d6252](https://github.com/sislelabs/kuso/commit/12d6252f73226ae3eea80fe490527175b75d024e))
- Fix(service): copy SecurityContext (and Resources) onto first production env in AddService ([53e4879](https://github.com/sislelabs/kuso/commit/53e48794d360fff36d1e5d2287429aa43d770fba))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([ad86f76](https://github.com/sislelabs/kuso/commit/ad86f7680f661ebed717d86dca84cda4047949ff))
- Docs(plans): per-service securityContext implementation plan ([ee0982c](https://github.com/sislelabs/kuso/commit/ee0982ce93f1291415ee26208673702abaab153e))
- Docs(smoke): record marketplace setpriv/caps crash found on first live smoke ([d2a1088](https://github.com/sislelabs/kuso/commit/d2a1088123afc5c8b4fb834294da5a43c6d4e086))

## [0.18.105] — 2026-07-02

### ✨ Features
- Feat(web): marketplace catalog page + deploy dialog + nav link ([e371095](https://github.com/sislelabs/kuso/commit/e37109555d6a6f7c47426520291f921c87325c19))
- Feat(web): marketplace feature client + hooks ([881a630](https://github.com/sislelabs/kuso/commit/881a63065d8e57178414843df6d8cc79653f13ca))
- Feat(cli): kuso marketplace list/info/deploy ([a0f9c3f](https://github.com/sislelabs/kuso/commit/a0f9c3f0811e642e3679da72ec480b4bb1b91aa3))
- Feat(marketplace): v1 catalog — umami, n8n, vaultwarden, gitea, metabase, plausible, listmonk ([663d121](https://github.com/sislelabs/kuso/commit/663d1218ba44e2f3eab6b8a8d8094529951608a0))
- Feat(marketplace): HTTP handler (list/get/icon/render) + mount ([ceed620](https://github.com/sislelabs/kuso/commit/ceed6202c6f0a0523693a79f8d2072ac0368b67a))
- Feat(marketplace): embedded catalog + first template (uptime-kuma) ([dab6bb5](https://github.com/sislelabs/kuso/commit/dab6bb552b8bee07456d8c2aeb0d6a3508a44cb2))
- Feat(marketplace): render engine — post-parse prompt substitution ([8671778](https://github.com/sislelabs/kuso/commit/8671778e1b0411b968bb6426d3b56e39f3a1a2fd))
- Feat(marketplace): manifest types + strict validation ([60a51ae](https://github.com/sislelabs/kuso/commit/60a51ae15857fa4526ad28f065a1b6393673e46c))

### 🐛 Bug Fixes
- Fix(marketplace): gitea whole-string DB host ref + guardrail rejects composite refs ([587835a](https://github.com/sislelabs/kuso/commit/587835afd41074aff819f429d8d26d3fa1d5c63e))
- Fix(web): surface apply errors + invalidate stale preview in deploy dialog ([073c831](https://github.com/sislelabs/kuso/commit/073c8314ce657d666ffa42ae31f10c6acdf655fa))
- Fix(marketplace): add json tags to Manifest/Prompt so wire keys are lowercase ([ff52c4a](https://github.com/sislelabs/kuso/commit/ff52c4a6bcc8546cb66b8be56e863b5498e1bb3b))
- Fix(marketplace): guard nil Entry in icon handler + cover Get/Icon ([0c60965](https://github.com/sislelabs/kuso/commit/0c609657a5336330a31c6a2e49df05461c1f51d1))

### 📝 Docs
- Docs(changelog): promote older entries into the archive ([50b7cd3](https://github.com/sislelabs/kuso/commit/50b7cd35519e7484c4d6c8f16a20afed4922a6c4))
- Docs(plans): correct import paths in marketplace plan (kuso/server, not github.com) ([70788f8](https://github.com/sislelabs/kuso/commit/70788f8afe5e1a5ab1c337ca162753de98f6d59a))
- Docs(smoke): marketplace one-click deploy smoke steps ([35da144](https://github.com/sislelabs/kuso/commit/35da14453112332f925fd2e50da6bedfc006158d))
- Docs(plans): one-click app marketplace implementation plan ([642aec9](https://github.com/sislelabs/kuso/commit/642aec91e024036de6ca92e9fa837fb70080893e))
- Docs(specs): marketplace — why not addon kinds; unified catalog surface ([3222f5b](https://github.com/sislelabs/kuso/commit/3222f5bb278081d8812830855f95ee7dc621b6ef))
- Docs(specs): one-click app marketplace design ([3c063e0](https://github.com/sislelabs/kuso/commit/3c063e0558eb8c5b37d0d13a8707fc07d1ccc9d8))

## [0.18.104] — 2026-07-02

### 🐛 Bug Fixes
- Fix(pkgupdates): keep sweeping stranded pods through a settle window ([b9168f3](https://github.com/sislelabs/kuso/commit/b9168f3e2efa9c659db960738223110b4bde6c50))

## [0.18.103] — 2026-07-02

### 🐛 Bug Fixes
- Fix(pkgupdates): finalize reboots promptly + reschedule stranded pods ([843b42c](https://github.com/sislelabs/kuso/commit/843b42c29379b3ba567185831f50e64cb66d24c4))

## [0.18.102] — 2026-07-02

### ✨ Features
- Feat(cli): accept bare node-label keys (valueless capability flags) ([2784da8](https://github.com/sislelabs/kuso/commit/2784da882114a57377d27afc2545697dbcabe1e5))

## [0.18.101] — 2026-07-02

### ✨ Features
- Feat(placement): support valueless node labels as capability flags ([7797da6](https://github.com/sislelabs/kuso/commit/7797da615142c1550b5b3c403a0a68e8b88436d2))

## [0.18.100] — 2026-07-02

### 🐛 Bug Fixes
- Fix: bound addon memory, log growth, and activator wake budget ([b59f86f](https://github.com/sislelabs/kuso/commit/b59f86f4918e3ae5236f8e209ae3d862284333e6))

## [0.18.99] — 2026-07-02

### 🐛 Bug Fixes
- Fix(security): harden fork previews, token revocation, build promotion, and RMW writes ([7643d36](https://github.com/sislelabs/kuso/commit/7643d36c3dc8544666ae509e58ff20e925156bc3))

## [0.18.98] — 2026-07-01

### ✨ Features
- Feat(web): best-in-class mobile incident experience ([28d061b](https://github.com/sislelabs/kuso/commit/28d061b172440b0c69baad0d70675cfba72eadd6))

## [0.18.97] — 2026-07-01

### 🐛 Bug Fixes
- Fix(env): don't leak plaintext env values from UnsetEnvScopedVar ([971a229](https://github.com/sislelabs/kuso/commit/971a229c1ae5285dc905b6ede341e78255594611))

## [0.18.96] — 2026-07-01

### ✨ Features
- Feat(web): right-click context menu on project cards ([1a536b7](https://github.com/sislelabs/kuso/commit/1a536b746cf13e620c17aa8cfbf49f2946e7f17b))

## [0.18.95] — 2026-07-01

### Other
- Merge: README refresh + 12 high-severity review fixes ([b2eca5b](https://github.com/sislelabs/kuso/commit/b2eca5bbfd22944c0efd8c8f126f818bddf3f009))

### 🐛 Bug Fixes
- Fix: medium + low findings from full-system review (33 fixes) ([dfb3b15](https://github.com/sislelabs/kuso/commit/dfb3b15ecd6b749ebdea167cc52e8266be77fb2d))
- Fix: 12 high-severity findings from full-system review ([38cf128](https://github.com/sislelabs/kuso/commit/38cf12805e6037d0edcf322f17a4b5c6be8abe0c))

### 📝 Docs
- Docs(readme): stop/start, one-click GitHub App, health/remediation, activator ([da74de3](https://github.com/sislelabs/kuso/commit/da74de3ec6a1398d4d29dd35bda93162f3b89cc7))

## [0.18.94] — 2026-07-01

### 🔨 Refactors
- Refactor(activator): restrained, editorial 404 (drop the maximalist version) ([b988f68](https://github.com/sislelabs/kuso/commit/b988f687cfa61b437503ce780cdbc82f9295406a))

## [0.18.93] — 2026-07-01

### ✨ Features
- Feat(activator): creative "4∅4" not-found page ([050d66d](https://github.com/sislelabs/kuso/commit/050d66d7339ef6b1ad40ff4bfa31cd7c7bee3dd1))

## [0.18.92] — 2026-07-01

### ✨ Features
- Feat(activator): branded "no service here" 404 for unmatched domains ([66ebd5e](https://github.com/sislelabs/kuso/commit/66ebd5e814e3eccb1764d0cb2a6730a58695fa8f))

### 🐛 Bug Fixes
- Fix(release): roll kuso-activator in lockstep with kuso-server ([d52157a](https://github.com/sislelabs/kuso/commit/d52157a28bc92518f1aeee1b58a77f5ed5a0b8ed))

## [0.18.91] — 2026-07-01

### ✨ Features
- Feat(stop): branded stopped page, project card stopped state, stop-whole-project ([ff69409](https://github.com/sislelabs/kuso/commit/ff6940998255edb8c554873d91d2842f355293fb))
- Feat(onboarding): one-click GitHub App creation + install summary + doctor webhook check ([b21cfb7](https://github.com/sislelabs/kuso/commit/b21cfb7ffe5381c7060f17e8d7534dee6a28543c))

## [0.18.90] — 2026-07-01

### ✨ Features
- Feat(cli,web): service stop/start surfaces ([de81e7c](https://github.com/sislelabs/kuso/commit/de81e7c8b47a5cbfa035525d0217ab890de4299c))
- Feat(service): hard stop/start — pin to 0 replicas, no wake-on-traffic ([42c5153](https://github.com/sislelabs/kuso/commit/42c51533274731a9d4c089f6e255fe2753a97540))

## [0.18.89] — 2026-06-28

### 🐛 Bug Fixes
- Fix(sql-browser): tables with enum columns wrongly shown read-only (no PK) ([6b0b006](https://github.com/sislelabs/kuso/commit/6b0b0069a662e5b7be2cf483215e82e3c63570f8))

## [0.18.88] — 2026-06-27

### 🐛 Bug Fixes
- Fix(web): clarify env-branch vs default-branch + drop no-op rollback chip ([0fbca7b](https://github.com/sislelabs/kuso/commit/0fbca7bfe0959aa73fdf9b9fa62db5f200defb03))

## [0.18.87] — 2026-06-27

### Other
- Style(failures): gofmt build-detector test table ([4a1295e](https://github.com/sislelabs/kuso/commit/4a1295e12629c7afa754e3655bca1aed633f1a5e))

### ✨ Features
- Feat(platform): health dashboard, build-hint card, truthful addon status ([75576d2](https://github.com/sislelabs/kuso/commit/75576d2799bde2238e679b0388c4a273bd4e9357))
- Feat(platform): reconcile-health API + remediation + build-hint surfacing + CLI ([f9da1a5](https://github.com/sislelabs/kuso/commit/f9da1a589dc0c7857558a4e442368ba2ba53b828))
- Feat(platform): failure-remediation + reconcile-health + remediator foundations ([118a929](https://github.com/sislelabs/kuso/commit/118a929d94b59123e954a974a0eed144dd37f7ba))

## [0.18.86] — 2026-06-25

### ✨ Features
- Feat(cli): usage, audit, ssh-keys, notification feed + users/groups/invites/config ([bb2ccb0](https://github.com/sislelabs/kuso/commit/bb2ccb0e342627b679d28973fc1495aa7f6fe240))
- Feat(cli): node management + service wake/drift + env-scoped domains ([33d2da2](https://github.com/sislelabs/kuso/commit/33d2da2c62804465f30b7106003973f40c6b0b85))
- Feat(cli): addon public-tcp, secret reveal, and update commands ([e0455d0](https://github.com/sislelabs/kuso/commit/e0455d07660411dd492442f3fdcfb5fddc9cb45d))

## [0.18.85] — 2026-06-25

### 🐛 Bug Fixes
- Fix(addons): drop immutable VCT annotation that broke all addon helm upgrades ([7ce05b7](https://github.com/sislelabs/kuso/commit/7ce05b720e763b8d4fb548617a2f6fc484bc2de5))

## [0.18.84] — 2026-06-25

### 🧪 Tests
- Test(httpx,placement): pin SSRF guard + placement matcher contracts ([592e7a3](https://github.com/sislelabs/kuso/commit/592e7a3dc19981c6f585547eff56db648ffae0a8))

## [0.18.83] — 2026-06-25

### ✨ Features
- Feat(cli,obs,ux): env-group/grant CLI, run cancel/rm, build --follow, verb-aware parity, addon-crash + prev-logs, projects memo ([6603934](https://github.com/sislelabs/kuso/commit/6603934455f9eeaf27cd7d35d73886f07a6b4536))

## [0.18.82] — 2026-06-25

### ✨ Features
- Feat(ux,perf): pre-build holding state, build deadline, HTTP liveness, OOM classify, drift cache, CLI+UI gaps ([e2cdf82](https://github.com/sislelabs/kuso/commit/e2cdf82b353eda2ee1f4e3cfa9f31b5b09894594))

### 🐛 Bug Fixes
- Fix(db): grant pods/portforward RBAC + stop relaying WS error frames as TCP data ([229dac1](https://github.com/sislelabs/kuso/commit/229dac1eb4e435ae1ab561425bfcbecb48d76417))

## [0.18.81] — 2026-06-24

### 🐛 Bug Fixes
- Fix(builds,envs,addons): stuck-build timeout, promote CAS, token+PVC leaks, env-editor round-trip ([2603f4c](https://github.com/sislelabs/kuso/commit/2603f4c321cdb03d861fae1e9d9a4d7c158f5eae))

## [0.18.80] — 2026-06-24

### 🐛 Bug Fixes
- Fix(envs): per-env DB isolation, TLS-secret + clone-PVC cleanup on delete ([ce3ccba](https://github.com/sislelabs/kuso/commit/ce3ccba437d86ee68dc032583cacb1bba5c51c88))

## [0.18.79] — 2026-06-24

### 🐛 Bug Fixes
- Fix(public-tcp): grant operator traefik RBAC + declutter the public-URL UI ([18848ea](https://github.com/sislelabs/kuso/commit/18848eaebada96b89f534e7f8af765744e047cf8))

## [0.18.78] — 2026-06-24

### 🐛 Bug Fixes
- Fix(env): per-env clone NAME suffix + canvas shows only the env's own addons ([e8bfda1](https://github.com/sislelabs/kuso/commit/e8bfda16b12a2d82cddcb370c5bc426bc2e0e8f0))

## [0.18.77] — 2026-06-23

### Other
- Merge: per-environment addon provisioning (kuso environment add gives new envs their own DB/redis/s3) ([baa4cc1](https://github.com/sislelabs/kuso/commit/baa4cc1e22aa1e1fdeb99476b423da29ab5416ca))

### ✨ Features
- Feat(env): kuso environment add provisions per-env addons by default ([e44d61e](https://github.com/sislelabs/kuso/commit/e44d61ebfa88d219fd72792f3e6a313a488d0bd2))
- Feat(previewdb): generalize PR clone path into env-scope-keyed EnsureEnvAddons ([d97c230](https://github.com/sislelabs/kuso/commit/d97c230cb8a7be3225e107370e0cade4fb61af81))

### 🐛 Bug Fixes
- Fix(cli): don't dump usage (or double-print) on runtime errors (#6) ([62db75e](https://github.com/sislelabs/kuso/commit/62db75e0125013855daa4dbb04a67e39463e535a))

### 📝 Docs
- Docs(plan): per-environment addon provisioning implementation plan ([0bc2983](https://github.com/sislelabs/kuso/commit/0bc298375ed4c62bcf66bb1a01fc59f37f93db5e))
- Docs(spec): per-environment addon provisioning design ([d003190](https://github.com/sislelabs/kuso/commit/d0031906b1a9553efd13bb1898715b5def7eee24))

## [0.18.76] — 2026-06-22

### ✨ Features
- Feat(service): inline rename in header + display name in build notifications ([4d1dbee](https://github.com/sislelabs/kuso/commit/4d1dbeebaaf2239fda8bc21a5b7999b69b1efa60))

## [0.18.75] — 2026-06-18

### 🐛 Bug Fixes
- Fix(runs): kuso run inherits the service's configured env vars ([cc886b6](https://github.com/sislelabs/kuso/commit/cc886b63abc2d6263858461496c834c45e41c1f5))
- Fix(release): commit deploy/kuso-activator.yaml on release; correct its tag ([fac0b8f](https://github.com/sislelabs/kuso/commit/fac0b8f455e1b9b8566589b0e6973ad341a88f1f))

## [0.18.74] — 2026-06-17

### 🐛 Bug Fixes
- Fix(scale-to-zero): activator as direct backend; fix cold-start dial races ([a8d29cf](https://github.com/sislelabs/kuso/commit/a8d29cfe54e52c3ae66b89fcb00e18b3ae27917f))

## [0.18.73] — 2026-06-17

### ✨ Features
- Feat(scale-to-zero): activator proxy + idle detector for sleep services ([f7c86d0](https://github.com/sislelabs/kuso/commit/f7c86d0d8cdd38450bd20b86b71e9beeed4301c3))
- Feat(cli): payload template — external-secrets guidance + redis addon + apply-safe comments ([103586f](https://github.com/sislelabs/kuso/commit/103586fbeb1cd4832ea4bcba2b89e965e179fc09))
- Feat(auth): configurable + disable-able session lifetime ([41c505a](https://github.com/sislelabs/kuso/commit/41c505ac44b40d148e28fab01d48aaf7064fa14f))

### 🐛 Bug Fixes
- Fix(spec): generated-secret export round-trip + shadow-guard on generate ([4993170](https://github.com/sislelabs/kuso/commit/4993170d1661413a7bdc72da83bf4fcbff402be3))

### 🧪 Tests
- Test(kube): regenerate kusoenvironments CRD golden for publicEnv ([421bdb9](https://github.com/sislelabs/kuso/commit/421bdb953629275f6bb34ea2295e52aa08a86669))

## [0.18.72] — 2026-06-14

### 🐛 Bug Fixes
- Fix(install): pgbouncer pg_hba md5 + missing publicEnv on env CRD — two fresh-install blockers ([afd7cf4](https://github.com/sislelabs/kuso/commit/afd7cf46f0a974c7e7a4891240f50ba98706bf02))
- Fix(postgres): store kuso role as md5 so pgbouncer auth works on fresh install ([158b73f](https://github.com/sislelabs/kuso/commit/158b73f6d80d5d035085350230ea3461adca0b63))

## [0.18.71] — 2026-06-14

### ✨ Features
- Feat(cli): kuso init --template payload ([9b4c249](https://github.com/sislelabs/kuso/commit/9b4c2492922479c4130cb9cc9d9fc739002f252b))
- Feat(spec): build-time env as a CRD field (buildArgs + publicEnv) ([c3d915c](https://github.com/sislelabs/kuso/commit/c3d915ca2ed8277695beb8623367d6a5704b2a36))
- Feat(spec): generated secrets in kuso.yml ({generate: hex32}, generate-once) ([8d851eb](https://github.com/sislelabs/kuso/commit/8d851ebe2c35857636b0e2b28aacf5df6718b77f))
- Feat(mcp): deploy tools — apply, build, set_env, set_secret, logs, status ([3149a16](https://github.com/sislelabs/kuso/commit/3149a16544772172eda695959d6809175c26b733))
- Feat(spec): expose release hook in kuso.yml (apply + create + export) ([a50e643](https://github.com/sislelabs/kuso/commit/a50e643fdae3ead90223d825a8a626298c2bb5eb))

### 🐛 Bug Fixes
- Fix(install): bump stale KUSO_SERVER_VERSION default + stop it drifting ([3a02f07](https://github.com/sislelabs/kuso/commit/3a02f074356f85afe60f0f4826226d07cb796430))

### 🧪 Tests
- Test(kube): regenerate CRD schema goldens for buildArgs/publicEnv/dockerfile ([0f37624](https://github.com/sislelabs/kuso/commit/0f3762422f699c32cc3db915bca08b916716554c))

## [0.18.70] — 2026-06-14

### 🐛 Bug Fixes
- Fix(install): apply kusoruns CRD so the operator doesn't crashloop ([3145c27](https://github.com/sislelabs/kuso/commit/3145c275e7cd63305ee7d65b98a7bd365ed0077f))
- Fix(release): stop dangling-operator-pin when operator image isn't rebuilt ([a6b6d14](https://github.com/sislelabs/kuso/commit/a6b6d141468393d1158fe9293f27ffad92ab01b7))
- Fix(drift): stop reporting per-env domain divergence as pending changes ([e506ed3](https://github.com/sislelabs/kuso/commit/e506ed37a6ee35e9b34c04fe7432d45958cbf7ea))
- Fix(hpa): scaleUp stabilization 60s->120s to ride out rollout metric gaps ([3da1b8a](https://github.com/sislelabs/kuso/commit/3da1b8ac3d157146892ccc535db8e46079c50107))

## [0.18.69] — 2026-06-11

### ✨ Features
- Feat(services): expose custom Dockerfile-path field in the UI ([84ee10b](https://github.com/sislelabs/kuso/commit/84ee10b3c25a13fd7bfff1812e1855c39f396b84))

## [0.18.68] — 2026-06-11

### ✨ Features
- Feat(addons): add MongoDB, RabbitMQ, and Valkey addon kinds ([a87a76f](https://github.com/sislelabs/kuso/commit/a87a76f15585f0b767b19b386785e5258274ed0b))

### 🐛 Bug Fixes
- Fix(env): unset now propagates to envs (drop orphaned inherited vars) ([307d60f](https://github.com/sislelabs/kuso/commit/307d60fb5080bc2c1f8df00c7468a964f532f7b0))

## [0.18.67] — 2026-06-11

### ✨ Features
- Feat(addons): per-addon postgres TLS opt-in (spec.tls) ([e467040](https://github.com/sislelabs/kuso/commit/e467040c54731850d887fd19db062b160170ecb7))
- Feat(cli): kuso project addon list/subscribe/unsubscribe ([e676abf](https://github.com/sislelabs/kuso/commit/e676abfb865dbca796e647c4ec81e263d0bf85c0))

### 🐛 Bug Fixes
- Fix(addons): restore redpanda to the add-addon catalog + canvas icon ([15da68a](https://github.com/sislelabs/kuso/commit/15da68a0dabb4a3c7feb894cc5aac6af268b75e3))

## [0.18.66] — 2026-06-11

### 🐛 Bug Fixes
- Fix(addons): postgres addon serves plaintext, conn uses sslmode=disable ([1f21ba9](https://github.com/sislelabs/kuso/commit/1f21ba97ffcc482e7579d77a8a41641866b8b537))

## [0.18.65] — 2026-06-11

### 🐛 Bug Fixes
- Fix(jobs+hpa): carry valueFrom into release/preview Jobs; tame HPA scaling ([76855c6](https://github.com/sislelabs/kuso/commit/76855c6dbd5d3b32223e52fa16e433c43a7fa02b))
- Fix(cli): decode the wrapped {values:{...}} addon secret in db connect ([b45732e](https://github.com/sislelabs/kuso/commit/b45732e137d1d5af96cea888245b8f114f3b2d0e))

## [0.18.64] — 2026-06-11

### 🐛 Bug Fixes
- Fix(notify): show the live-app link for auto-host services on build success ([71abefd](https://github.com/sislelabs/kuso/commit/71abefd28362f0ffc12379dc452d47b483300681))

## [0.18.63] — 2026-06-11

### ✨ Features
- Feat(incidents): per-project opt-in for the incident agent ([e550501](https://github.com/sislelabs/kuso/commit/e55050122d62d405ad172ca7400fe677701404f7))

### 🐛 Bug Fixes
- Fix(github): tolerate App-install redirect on the OAuth callback ([539c107](https://github.com/sislelabs/kuso/commit/539c1078d5c9b1c066b2f27fafd04ef2b0cabb72))
- Fix(addons): postgres conn uses sslmode=no-verify so node apps connect ([e34a265](https://github.com/sislelabs/kuso/commit/e34a2658c096eba459f8f1451d3d47da5302f06e))

## [0.18.62] — 2026-06-11

### ✨ Features
- Feat(github): make adding another org a first-class action ([5cde943](https://github.com/sislelabs/kuso/commit/5cde94318b14314bdacd25a65b8a0a42a31fa465))

## [0.18.61] — 2026-06-11

### 🐛 Bug Fixes
- Fix(security): close auth/WS gaps, secret RMW races, and env-override loss ([f56d01b](https://github.com/sislelabs/kuso/commit/f56d01b4fb39c319559cb1bc7707d8f2299c0d66))

## [0.18.60] — 2026-06-11

### 🐛 Bug Fixes
- Fix(incidents): keep the Claude Code token fresh (it expires ~daily) ([4bc0619](https://github.com/sislelabs/kuso/commit/4bc0619f7548635ca1ee1425b0232546c0dc6127))

## [0.18.59] — 2026-06-10

### ✨ Features
- Feat(incidents): settings page to enable + configure the incident agent ([6153444](https://github.com/sislelabs/kuso/commit/61534441b9895656366654fbd25f0cf2c17f3412))

### 📝 Docs
- Docs(spec): incident-agent settings page design ([f76893b](https://github.com/sislelabs/kuso/commit/f76893b15e78a43cf3868110cab445487760bb6f))

## [0.18.58] — 2026-06-10

### ✨ Features
- Feat(incidents): implement-phase graceful no-repo + clone-only plumbing test ([f1ffe91](https://github.com/sislelabs/kuso/commit/f1ffe91f1557f4966f3ad922388332aec1189b42))

## [0.18.57] — 2026-06-10

### 🐛 Bug Fixes
- Fix(incidents): server honors ?state= filter; bot list-envelope; manifest no longer clobbers channel id ([ba65b5c](https://github.com/sislelabs/kuso/commit/ba65b5c14776b0c06794ef8227ebd8123075c028))

## [0.18.56] — 2026-06-10

### 🐛 Bug Fixes
- Fix(incidents): live-e2e fixes — KUSO_TOKEN optional, Service :80, CLI list envelope ([ee8dc4d](https://github.com/sislelabs/kuso/commit/ee8dc4d548aba33e0e65d8b58ab9ea9e33023b2c))

## [0.18.55] — 2026-06-10

### Other
- Build(incidents): make targets for agent + bot images; pin bot deploy to v0.18.55 ([5ae2200](https://github.com/sislelabs/kuso/commit/5ae2200d591eed9fd4f029d59974c0e75b976e53))

### ✨ Features
- Feat(incidents): autonomous incident-response agent ([e5e3dd6](https://github.com/sislelabs/kuso/commit/e5e3dd67aea10296b727f3b86b4891369e01ce8b))

### 📝 Docs
- Docs(spec): autonomous incident-response agent design ([2d68882](https://github.com/sislelabs/kuso/commit/2d6888278e518a44b027a8757c0b3df4545ee6a2))

## [0.18.54] — 2026-06-10

### 🐛 Bug Fixes
- Fix(audit): use Postgres $N placeholders, not SQLite ? ([6658259](https://github.com/sislelabs/kuso/commit/6658259c3d44bd382083272ae3fc891d5d447b5d))

## [0.18.53] — 2026-06-10

### ✨ Features
- Feat(addons): data browser/editor on the postgres SQL tab ([1464108](https://github.com/sislelabs/kuso/commit/1464108543c9a684c62c322b9865f931e5d09983))

### 📝 Docs
- Docs(spec): addon data browser/editor design ([9b8e80d](https://github.com/sislelabs/kuso/commit/9b8e80d1a113af7ecd5819ebd4e65fbaad75f900))

## [0.18.52] — 2026-06-10

### 🐛 Bug Fixes
- Fix(pkgupdates): parse drain pod-list with jq, not fragile awk ([5c09f45](https://github.com/sislelabs/kuso/commit/5c09f4500cc104be82de487adfbccc420c93635d))

### 📝 Docs
- Docs(pkg-probe): note eviction RBAC is core-group, not policy (verified live) ([a3a497f](https://github.com/sislelabs/kuso/commit/a3a497f61b4c3731c900e8a1f242acb4ab01ffc3))

## [0.18.51] — 2026-06-10

### ✨ Features
- Feat(pkgupdates): daily aggregated update notification + rolling node drain ([4fd3094](https://github.com/sislelabs/kuso/commit/4fd3094a89fe4908ed936efca77dc16034f076a1))

## [0.18.50] — 2026-06-09

### 🐛 Bug Fixes
- Fix(cli): kuso upgrade falsely reported "timed out after 15m" on success ([c29fcb0](https://github.com/sislelabs/kuso/commit/c29fcb03be743c27269bab593c4ee202ac61ca1f))

## [0.18.49] — 2026-06-09

### 🐛 Bug Fixes
- Fix(addons): emit DIRECT_URL conn key so Prisma migrations skip the pooler ([94ddc12](https://github.com/sislelabs/kuso/commit/94ddc124651f073b182c829e949115c1b6c1d82f))

## [0.18.48] — 2026-06-08

### ✨ Features
- Feat(deploy): allow command override for any runtime, not just worker ([425a228](https://github.com/sislelabs/kuso/commit/425a2282182a02aa0c77e9032bb5172ca7b8e6fa))
- Feat(builds): custom Dockerfile filename per service ([034ecc7](https://github.com/sislelabs/kuso/commit/034ecc77a1c9d1340502d6082a583e6cbb61c128))
- Feat(addons): redpanda (Kafka) addon kind ([480fe97](https://github.com/sislelabs/kuso/commit/480fe970c1e787c49fdf2bd441734dbef88a77e7))
- Feat(import): docker-compose → kuso import (CLI + web) ([74aa708](https://github.com/sislelabs/kuso/commit/74aa708ed1be64d9141aaaa00684011d25ad0f06))

### 🐛 Bug Fixes
- Fix(rbac): grant kuso-server get/list services (node-bootstrap registry lookup) ([2bfd651](https://github.com/sislelabs/kuso/commit/2bfd651c006130eb71c3a7018bd35c29fbedb7fb))
- Fix(nodejoin): auto-wire in-cluster registry on joining nodes ([a5284cf](https://github.com/sislelabs/kuso/commit/a5284cfd95e26b65b063a164d6008cf6e616e647))
- Fix(nodejoin): drop 'set +o history' — dash aborts on it ([c1cdf3c](https://github.com/sislelabs/kuso/commit/c1cdf3c9b5aeeea028cd3717338f4f594c03a5e4))
- Fix(addons): clickhouse pass CLICKHOUSE_PASSWORD to container env ([f980867](https://github.com/sislelabs/kuso/commit/f980867e96a250906873d87fa4cf9ccd47c45467))
- Fix(migrate): normalize Coolify base_directory + dedupe/filter env vars ([ab5f766](https://github.com/sislelabs/kuso/commit/ab5f7667079a50ff4b0f2e1498e3454e9adc743d))
- Fix(crd): drop propertyNames from kusobuilds.buildEnv (unbreaks apply) ([22800de](https://github.com/sislelabs/kuso/commit/22800de49209694074ab9de332ec0ac20ad9900c))
- Fix(security): validate spec.dockerfile against shell-injection ([053be32](https://github.com/sislelabs/kuso/commit/053be32799e783b0ddf2769aaac0e90d656a89d6))
- Fix(addons): clickhouse writable users.d (non-root entrypoint rewrite) ([b6c3718](https://github.com/sislelabs/kuso/commit/b6c37188937fd5eefbd48e9452549efc19de23a1))
- Fix(addons): redpanda rpc-addr binds 0.0.0.0, advertises service DNS ([4d05fa5](https://github.com/sislelabs/kuso/commit/4d05fa5f1af8ffdfdd245db59c50bbd7f80e5c67))
- Fix(addons): redpanda writable /etc/redpanda + HOME (non-root) ([703a27f](https://github.com/sislelabs/kuso/commit/703a27f589192b92a63cca2ffef3ab66601d7bf3))
- Fix(addons): run redpanda via image entrypoint (rpk), not raw binary ([fbb88e5](https://github.com/sislelabs/kuso/commit/fbb88e50876ebe88b4d965149c1df2bd12d85a7f))
- Fix(addons): redpanda args as separate argv tokens ([c286aec](https://github.com/sislelabs/kuso/commit/c286aec11ff06bfbe530e9b8768e865e937e20fb))
- Fix(addons): redpanda args must be one flag+value string each ([98cca3f](https://github.com/sislelabs/kuso/commit/98cca3f3e5876374ee9bff87f00f348c6713d78f))
- Fix(crd): add redpanda to KusoAddon spec.kind enum ([70c4159](https://github.com/sislelabs/kuso/commit/70c4159783573e25d415ba004528b493427ef44f))
- Fix(import): map only implemented addon kinds + correct conn URL key ([10ce96e](https://github.com/sislelabs/kuso/commit/10ce96edc4a0a29cc316e122e9c7bbc4c15b2f0e))

### 📝 Docs
- Docs(nodejoin,skill): registry wiring, KUSO_K3S_URL, firewall ports + v0.18 features ([c47510a](https://github.com/sislelabs/kuso/commit/c47510aa2c9c29b9daf41d3775a17991e616dec9))
- Docs(import): docker-compose → kuso import design spec ([1847586](https://github.com/sislelabs/kuso/commit/1847586055fee3880379ce99b5dc031222165cd7))

## [0.18.33] — 2026-06-04

### 🐛 Bug Fixes
- Fix(crd): align volume schema field names with KusoVolume (sizeGi/accessMode) ([33a81d3](https://github.com/sislelabs/kuso/commit/33a81d3c15c8fc66a65a1fd0ad3d784f20b16a7b))

## [0.18.32] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): nixpacks build-env values with spaces no longer break the build ([a287a4e](https://github.com/sislelabs/kuso/commit/a287a4e9281b2dd7457e4fe49bb2ee7d67a4c697))

### 📝 Docs
- Docs(migration): log NODE_ENV + dockerfile build-env fixes, full re-verify ([4bc6fb3](https://github.com/sislelabs/kuso/commit/4bc6fb3f1c295c9ff8d20d8059c724817574b352))

## [0.18.31] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): pass build-time env to raw-Dockerfile builds as build-args ([c275215](https://github.com/sislelabs/kuso/commit/c2752157e741d21dce4c0924eadc2083c9e94d66))

## [0.18.30] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): don't inject NODE_ENV (and runtime-only keys) into the build ([a4eb0ff](https://github.com/sislelabs/kuso/commit/a4eb0ff730d2c8a2714b5fa5fdd685f73ef8f2b1))

### 📝 Docs
- Docs(migration): log env-propagation fix + projects-grid feature ([f4a0342](https://github.com/sislelabs/kuso/commit/f4a0342136c9eb4fa2913f84cba05d1e09c2992a))

## [0.18.29] — 2026-06-04

### ✨ Features
- Feat(projects): per-user starring + folders + equal-height cards ([afd3002](https://github.com/sislelabs/kuso/commit/afd300225d8417fec930c48c2c3e29cd9fd6b05b))

## [0.18.28] — 2026-06-04

### 🐛 Bug Fixes
- Fix(env): explicit per-env override marker stops stale seeds shadowing service ([c98c47e](https://github.com/sislelabs/kuso/commit/c98c47e3306ca63346e9b9b601c8fd9aab65edf0))

## [0.18.27] — 2026-06-04

### 🐛 Bug Fixes
- Fix(ui): project card domain falls back to detected frontend's default host ([dc7ec8d](https://github.com/sislelabs/kuso/commit/dc7ec8db8aacfefccb17a8fb6aafad6cb06c8668))

### 📝 Docs
- Docs(migration): full e2e results — 11/14 apps verified (DB parity + pooler query + HTTP) ([8cefc78](https://github.com/sislelabs/kuso/commit/8cefc7894f9ce1f69c97067107757c0c2489b81b))
- Docs(migration): runtime blocker chain resolved (v0.18.25 env-ref, v0.18.26 netpolicy); all 13 apps Running ([cf53ac1](https://github.com/sislelabs/kuso/commit/cf53ac119631d6a59ad0d7297042487f3fa4bdf5))

## [0.18.26] — 2026-06-04

### 🐛 Bug Fixes
- Fix(netpolicy): allow project egress to the cluster-DB pooler/PG ([3eab6ba](https://github.com/sislelabs/kuso/commit/3eab6ba3f2480d71364d92553e89434987f6989b))

## [0.18.25] — 2026-06-04

### 🐛 Bug Fixes
- Fix(env): stale unresolved ${{ }} literal is not a per-env override ([0aa8936](https://github.com/sislelabs/kuso/commit/0aa89361d1024899aabf6b58b571fcd50f34fa9f))

### 📝 Docs
- Docs(migration): final session status — 14 apps migrated, env-ref propagation bug root-caused ([94512ce](https://github.com/sislelabs/kuso/commit/94512ce68d834d50ef70bdfadbb81333f18f262f))

## [0.18.24] — 2026-06-04

### 🐛 Bug Fixes
- Fix(apply): resolve ${{ addon.KEY }} refs in pending mode (kuso apply) ([3f0a3ff](https://github.com/sislelabs/kuso/commit/3f0a3ff6fc52dc6e463ee061c8a68b762bd77fd9))

### 📝 Docs
- Docs(migration): build-env feature shipped (v0.18.23); 6 apps fully migrated ([36325f7](https://github.com/sislelabs/kuso/commit/36325f73c30e0ffaa37603655ef05e1c6a729c5a))

## [0.18.23] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): export NIXPACKS_* build-env into nixpacks process env (toolchain selection) ([e1af453](https://github.com/sislelabs/kuso/commit/e1af45347cf149e6f67e2fe3721642733e612033))

## [0.18.22] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): pass build-time env to nixpacks --env (toolchain keys read at plan time) ([2af5788](https://github.com/sislelabs/kuso/commit/2af57888e7ccbffc9d5c973acdd9228d28ecbda8))

## [0.18.21] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): inject build-time env in the REAL renderer (buildcontroller, not the dead chart) ([62bc4fb](https://github.com/sislelabs/kuso/commit/62bc4fb47c2faadc23289bc1946d2c1e4852e76a))

## [0.18.20] — 2026-06-04

### 🐛 Bug Fixes
- Fix(builds): validate build-env keys (command-injection hardening) ([c567636](https://github.com/sislelabs/kuso/commit/c567636efd7a8cc073d29c0034529b4624c8ba7f))

## [0.18.19] — 2026-06-04

### ✨ Features
- Feat(builds): build-time env injection (resolve service env → bake into image) ([7b279a9](https://github.com/sislelabs/kuso/commit/7b279a9e095d5ae812c476925f3d69400ad83b92))

### 📝 Docs
- Docs(migration): BLOCKER — kuso has no build-time env injection (3 Prisma/Next builds fail) ([c25f64a](https://github.com/sislelabs/kuso/commit/c25f64a1459e7994a91b1f4ee006d57edb6dd829))
- Docs(migration): 6 apps migrated (issue-board,starter,db-course,products,oakleaf,novella30) + ownership fix ([41aafad](https://github.com/sislelabs/kuso/commit/41aafad5ad40691f5b578a4b265203f0583f1c86))
- Docs(migration): Phase 1 matrix + kuso.yml apply flow ([d6b0344](https://github.com/sislelabs/kuso/commit/d6b0344d9f4fb7761339344dc1cb92ce373a4857))
- Docs(migration): Phase 0 pooler shipped+verified; log PVC-drift follow-up ([7563b51](https://github.com/sislelabs/kuso/commit/7563b517bd5377daa28db9d3a59caf2e99c109a7))

### 🧹 Chores
- Chore: gitignore migration/ workdir (holds plaintext secrets) ([cf96bc4](https://github.com/sislelabs/kuso/commit/cf96bc4e3591fe92b8c67e620d01916be9ef449a))

## [0.18.17] — 2026-06-04

### ✨ Features
- Feat(cluster-db): shared auth_query PgBouncer in front of the cluster Postgres ([6658273](https://github.com/sislelabs/kuso/commit/66582733cfee861c71579ab09a752f35387e0e53))

## [0.18.16] — 2026-06-04

### ✨ Features
- Feat(settings): unify cluster database + instance-addons into one page ([bbcdca2](https://github.com/sislelabs/kuso/commit/bbcdca2db828d8d8854ab4bb0f532fe45642717a))

## [0.18.15] — 2026-06-04

### 🐛 Bug Fixes
- Fix(cluster-db): valid RFC-1123 name for the cluster PG addon + reserve kuso- prefix ([185bc66](https://github.com/sislelabs/kuso/commit/185bc66ec6b39a10877635c5fb53e1d605348368))

## [0.18.14] — 2026-06-04

### 🐛 Bug Fixes
- Fix(previews): wait for the env image before migrating (image-after-seed race) ([d3d37c9](https://github.com/sislelabs/kuso/commit/d3d37c90dfaa70f0a979ced1268850c1002759d3))

## [0.18.13] — 2026-06-04

### 🐛 Bug Fixes
- Fix(previews): dedupe redundant seed+migrate jobs per reopen ([3af1ff3](https://github.com/sislelabs/kuso/commit/3af1ff36ffc583a30c71dc8a791413a9562fdf1d))

## [0.18.12] — 2026-06-02

### 🐛 Bug Fixes
- Fix(previews): rewrite in-cluster service DNS so preview frontend SSRs its OWN API ([37f3122](https://github.com/sislelabs/kuso/commit/37f312200e8a05a0e28f687f80d2550d19f278a0))

## [0.18.11] — 2026-06-02

### 🐛 Bug Fixes
- Fix(previews): migrate Job must wait for the clone DB to accept connections ([749ae53](https://github.com/sislelabs/kuso/commit/749ae534c74bdac210961a914ae58f02fac61df2))

## [0.18.10] — 2026-06-02

### 🐛 Bug Fixes
- Fix(previews): run migrations after the seed, not at build-promote ([93f8f67](https://github.com/sislelabs/kuso/commit/93f8f67d18c95e1cee75952fc2fdb46b2d15148a))

### 📝 Docs
- Docs(spec): preview migrate-after-seed — couple migration to the seed, not the build ([cc616d2](https://github.com/sislelabs/kuso/commit/cc616d23416e7305accd86daa23531f6add58dd8))

## [0.18.9] — 2026-06-02

### ✨ Features
- Feat(previews): run service release hook against preview DB ([c539c1e](https://github.com/sislelabs/kuso/commit/c539c1ee81560942fb1f10e6ca173f59637dddd7))

### 🐛 Bug Fixes
- Fix(canvas): show only the env's DB, not both shared + per-PR clone ([5bf93e3](https://github.com/sislelabs/kuso/commit/5bf93e36695e7b4846a161abbb7719c2a49522c2))

### 📝 Docs
- Docs(spec): preview release hook — run service release Job against preview DB ([6af8e83](https://github.com/sislelabs/kuso/commit/6af8e8308eaac00f39d0d80e74d5045b468995cb))

## [0.18.8] — 2026-06-02

### ✨ Features
- Feat(ha): add spreadPolicy to kusoenvironments CRD schema + golden ([2621944](https://github.com/sislelabs/kuso/commit/2621944bf31b2594f87bb1aefd45539f2a6a420e))

### 🐛 Bug Fixes
- Fix(preview): repoint DB secretKeyRef envVars (READ_URL) to clone DB ([9ee394c](https://github.com/sislelabs/kuso/commit/9ee394c6a847bb23313b593a875e048392cc0d39))
- Fix(preview): seed job waits for Postgres readiness before dumping ([95d5beb](https://github.com/sislelabs/kuso/commit/95d5beb7746c70881d2939c09f1119ec0e1c279b))
- Fix(autoscale): guarantee a CPU request so the HPA can actually scale ([a219895](https://github.com/sislelabs/kuso/commit/a219895c54cf7568a7461693067bb81171b65a99))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.8 ship) ([a120803](https://github.com/sislelabs/kuso/commit/a120803f4901e50445ca6c2dd0ae330dbcb7f5a0))

## [0.18.7] — 2026-06-02

### ✨ Features
- Feat(ha): resolve + stamp spreadPolicy from live node count ([0af23eb](https://github.com/sislelabs/kuso/commit/0af23ebeba5f069532b313476c8551587fe4fac6))
- Feat(ha): spreadPolicy field + chart hard/soft topology spread ([119e53c](https://github.com/sislelabs/kuso/commit/119e53c9e4ec1d839efa0195bf8ba74d10390a70))

### 🐛 Bug Fixes
- Fix(pkg-updates): reboot path left node cordoned (post-reboot Job re-run) ([d072e56](https://github.com/sislelabs/kuso/commit/d072e561c372491ebc9a09093d07ac6f33f21041))

### 📝 Docs
- Docs(spec): guaranteed replica spread across nodes (HA) ([e74ae4b](https://github.com/sislelabs/kuso/commit/e74ae4b526125e58505d8d5bdddc519b262f689a))

### 🧪 Tests
- Test(ha): chart-render assertions for spreadPolicy ([a2258de](https://github.com/sislelabs/kuso/commit/a2258deb4d294583a2baf116e040aabc846511d0))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.7 ship) ([2685176](https://github.com/sislelabs/kuso/commit/2685176bad6ca9d98068bf8dde47d9c6fa132370))

## [0.18.6] — 2026-06-01

### Other
- Feat(pkg-updates) phase 3+4: apply patches + reboot orchestration ([a6430aa](https://github.com/sislelabs/kuso/commit/a6430aa0a97bbc98aa6c1a50435f466cec8a9fe5))
- Feat(pkg-updates) phase 2: advisory surface + notify ([e4ea1fd](https://github.com/sislelabs/kuso/commit/e4ea1fdfe4842ce30cb26fc8c6a079d5c6b4ae4b))
- Feat(pkg-updates) phase 1: host package-update probe DaemonSet ([47d2baf](https://github.com/sislelabs/kuso/commit/47d2baf9fa65d1f8fb8580d1d2f4ce14538a1fa3))

### 🐛 Bug Fixes
- Fix(backuphealth): don't @here-page when backups were never configured ([edd17c8](https://github.com/sislelabs/kuso/commit/edd17c8ba385fe2ca8211224ccc951b3057ada78))
- Fix(cron): http crons crashloop with CreateContainerConfigError ([3cdb1ec](https://github.com/sislelabs/kuso/commit/3cdb1ec4f6e399c1b13821a45947881d1671883c))

### 📝 Docs
- Docs(spec): host package-update advisory + patch orchestration ([4d8ec48](https://github.com/sislelabs/kuso/commit/4d8ec489573bea460101f65d8da92866b5bd4a46))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.6 ship) ([64c3815](https://github.com/sislelabs/kuso/commit/64c3815d8ce31bb1d0f9ef076cd993b983035755))

## [0.18.5] — 2026-05-30

### 🐛 Bug Fixes
- Fix(projects): card domain links to the base domain + add settings shortcut ([db84a2f](https://github.com/sislelabs/kuso/commit/db84a2f1aaa15318820ad6a8a8cb45fb3895ebef))
- Fix(auth): don't log out the admin when they change a group they're in ([a982977](https://github.com/sislelabs/kuso/commit/a98297778d8f96afb5691e3bcea7f15e5a102331))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.5 ship) ([5e63f1d](https://github.com/sislelabs/kuso/commit/5e63f1df259f6bc3451e277ec92b6a7c5645816f))

## [0.18.4] — 2026-05-30

### 🐛 Bug Fixes
- Fix(access): click-to-add multi-select popovers for members + grants ([2861c18](https://github.com/sislelabs/kuso/commit/2861c185d04c41e924bf61dee6546065b341a5c8))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.4 ship) ([e7e754b](https://github.com/sislelabs/kuso/commit/e7e754b642dce73e038036b66be15d6717265ded))

## [0.18.3] — 2026-05-30

### ✨ Features
- Feat(groups): show + manage group members (roster, not blind add/remove) ([2694dc4](https://github.com/sislelabs/kuso/commit/2694dc4f04339b5fb3fb38a905ad309bb6a030f9))
- Feat(users): admin can set a user's instance role from the Users page ([fedb1eb](https://github.com/sislelabs/kuso/commit/fedb1ebf2a935bc308e3e061026f4a4f2784e071))

### 🐛 Bug Fixes
- Fix(notifications): keep the Discord mention picker open on select ([ccc15f8](https://github.com/sislelabs/kuso/commit/ccc15f834ca907ecccba1bd0ad53065375399edf))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.3 ship) ([360e721](https://github.com/sislelabs/kuso/commit/360e7218e2ccd2c93ac74dac597f388f17be638e))

## [0.18.2] — 2026-05-30

### 🐛 Bug Fixes
- Fix(notifications): persist per-event Discord mention rules server-side ([b0e72d0](https://github.com/sislelabs/kuso/commit/b0e72d03940ed98f141646e325d1709355eab658))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.2 ship) ([2d7f1a9](https://github.com/sislelabs/kuso/commit/2d7f1a911b91595327bf3744eeefb7b39c434761))

## [0.18.1] — 2026-05-30

### 🐛 Bug Fixes
- Fix(db): drop carried-over indexes before recreating in LogLine partition migration ([146f16c](https://github.com/sislelabs/kuso/commit/146f16c1fc5a8030207fcaaab3753878bce98820))
- Fix(notifications): persist explicit "none" Discord mention over @here default ([3208b14](https://github.com/sislelabs/kuso/commit/3208b14d916ebb071cb7091c0e3c8fd0b82ded61))

### 🔨 Refactors
- Refactor: decouple served-app domain from the kuso.sislelabs.com literal ([04c3609](https://github.com/sislelabs/kuso/commit/04c3609d382b4f02b62adf8c5077446c72884977))
- Refactor(db): purge SQLite dialect — native Postgres $N + ON CONFLICT ([a9561c0](https://github.com/sislelabs/kuso/commit/a9561c00a4285c35d8e222755d8e0a454a9ea41b))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.1 ship) ([74c6ba9](https://github.com/sislelabs/kuso/commit/74c6ba9204e6d3b3677f950828a569f8460f43af))

## [0.18.0] — 2026-05-30

### Other
- M3: latency histograms + schema-migration gauges on /metrics ([2ef8384](https://github.com/sislelabs/kuso/commit/2ef8384b1a553e3c12a4d8bcf9c845857691cb25))
- M2: reconciler tests for the load-bearing untested paths ([4967bed](https://github.com/sislelabs/kuso/commit/4967bed39c91e820ad583aa9744b042e8a1d653e))
- M1: versioned DB migrations (runner + first migration + ops surfacing) ([afe5eb2](https://github.com/sislelabs/kuso/commit/afe5eb294b240bd69875f576a6a21f86bbe81a49))

### 🐛 Bug Fixes
- Fix(web): project card — stack repo/domain rows + service-domain fallback + correct link ([7d39973](https://github.com/sislelabs/kuso/commit/7d39973bda814ab358693470b033031d2b06cd39))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (pre-v0.18.0 ship) ([ec9e3d9](https://github.com/sislelabs/kuso/commit/ec9e3d905a7b781167079def9be376d489ecf2fd))

## [0.17.29] — 2026-05-30

### ✨ Features
- Feat(previews): clone instance-pg addons into isolated per-PR databases (tier 3) ([63a816c](https://github.com/sislelabs/kuso/commit/63a816ccdb571440d4df6e0281eb83ae1f15e069))
- Feat(addons): record + revert addon config revisions (tier 3) ([0b9b83e](https://github.com/sislelabs/kuso/commit/0b9b83eca67b7fbd851cfaf8170b95d4f35d4d6f))
- Feat(services): per-service CPU/memory requests+limits (tier 3) ([ba9f535](https://github.com/sislelabs/kuso/commit/ba9f5352c3bf40227bd9114882a2b7a06c782ed9))
- Feat(reliability): operator blind-spot signals — poller liveness, registry GC, webhook health (tier 2) ([0c780a9](https://github.com/sislelabs/kuso/commit/0c780a98ef2666f56da122e358ba19638c22d6a0))
- Feat(reliability): surface control-plane backup health + addon-PVC orphan trail (tier 1) ([91ff76e](https://github.com/sislelabs/kuso/commit/91ff76ea6c7b7cda9f60b9185c5935564d0c89f4))
- Feat(github): per-service repo routing + editable default repo + card fallback ([7b5d82f](https://github.com/sislelabs/kuso/commit/7b5d82f3f1964e786056f48c76d9cac2a91e952a))
- Feat(web): make the project card's GitHub repo row clickable ([ed97870](https://github.com/sislelabs/kuso/commit/ed97870309d2fad5494669a4b21a02a24833bd3d))

## [0.17.28] — 2026-05-30

### ✨ Features
- Feat(builds): rollback window — keep last N images, prune older, records persist ([c3002ed](https://github.com/sislelabs/kuso/commit/c3002ed242fb46d5bdefd755060019c6be307bb6))
- Feat(builds): archive build summaries so deployment history survives cleanup ([315535e](https://github.com/sislelabs/kuso/commit/315535ec49c8ead24f8caa849dfcb65a47a2e1f6))
- Feat(web): role v2 UI — 3-role pickers, project access panel, env masking (phase 5) ([bc7f971](https://github.com/sislelabs/kuso/commit/bc7f9717107b943ec6294a2466df82a346047753))
- Feat(authz): role v2 grant-management API (phase 4) ([1bcbbd0](https://github.com/sislelabs/kuso/commit/1bcbbd0ea87419b49a42c1d47cedbff5288b3e81))
- Feat(authz): role v2 data model — ProjectGrant + user roles + migration (phase 2) ([09c5a55](https://github.com/sislelabs/kuso/commit/09c5a5577efe9bb4fa46c250a016a51588e210ee))
- Feat(authz): role system v2 core — viewer/editor/admin (phase 1+3) ([eeb9f47](https://github.com/sislelabs/kuso/commit/eeb9f47ef49b34f2de7fb6c735bbcfc6be47a10f))

### 🐛 Bug Fixes
- Fix(authz): instance-addon picker gate — addons:write → authenticated ([8aa5d9b](https://github.com/sislelabs/kuso/commit/8aa5d9b216daab8bbe99456d3a9c99baec3787c0))
- Fix(authz): close role-v2 client + stale-gate gaps from code review ([9e1fe6e](https://github.com/sislelabs/kuso/commit/9e1fe6e3d19463caba477065e827198318312e76))

### 📝 Docs
- Docs(spec): role v2 — sql console + null-inherit clarifications ([181cf7d](https://github.com/sislelabs/kuso/commit/181cf7d543b5784be592eb16dba5703e97f9ddee))
- Docs(spec): role system v2 design (viewer/editor/admin, hybrid grants) ([74edc97](https://github.com/sislelabs/kuso/commit/74edc9712c9ac28bae9ac54ff1c172e9ca3ac8ae))

## [0.17.27] — 2026-05-30

### ✨ Features
- Feat(canvas): surface per-env custom domain on node + overlay URL ([9288cc8](https://github.com/sislelabs/kuso/commit/9288cc8a6c91201097cb0360b65cd730619951cb))

### 🐛 Bug Fixes
- Fix(previews): seed Job DNS/db-name + cascade-delete on PR close ([2f2f042](https://github.com/sislelabs/kuso/commit/2f2f042144c682c5fe75b5124228fdf2d5a2cadf))

### 📝 Docs
- Docs(skill): rewrite env/secrets handling + add domains/previews; full review ([403e184](https://github.com/sislelabs/kuso/commit/403e1849634e302620d2d0fef45678d6c46f9765))

## [0.17.26] — 2026-05-29

### 🐛 Bug Fixes
- Fix(projects): base-domain change now rewrites env hosts (FQN→short bug) ([f023dbf](https://github.com/sislelabs/kuso/commit/f023dbf42ccb081f2747dff10777779c5a1e285f))

## [0.17.25] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): self-heal recreated preview env image + pin previews to 1 replica ([e260538](https://github.com/sislelabs/kuso/commit/e26053820c65a792402782ff7cf6780b0ca9b0bb))

## [0.17.24] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): stop addon over-mount into preview + production envs ([1085649](https://github.com/sislelabs/kuso/commit/1085649c68282cc0f9bcfc0f1c0ff97bf44d717a))
- Fix(crd): add previews.baseDomain to KusoProject CRD schema ([2a6f03a](https://github.com/sislelabs/kuso/commit/2a6f03ab9b40cbb57d8011e8ea4ca6b4085fb4c3))

## [0.17.23] — 2026-05-29

### ✨ Features
- Feat(previews): custom preview base domain + fix preview-DB-clone password drift ([f85fc4c](https://github.com/sislelabs/kuso/commit/f85fc4c353ff00e0dcf4c0233df4cb59e4bb755c))

## [0.17.22] — 2026-05-29

### ✨ Features
- Feat(env): per-env env-var overrides + fix AddEnvironment service-ref rescope ([148ae71](https://github.com/sislelabs/kuso/commit/148ae711ded25824e8ee6bbef1a5d0a31b58da79))

### 🐛 Bug Fixes
- Fix(rbac): grant kuso-server delete on PVCs so `project delete --purge-data` works ([4b42e12](https://github.com/sislelabs/kuso/commit/4b42e12f57795146f48ed5b6decd5b357cde3ab6))

## [0.17.21] — 2026-05-29

### 🐛 Bug Fixes
- Fix(projects): use list+delete for project-scoped secret cleanup (no deletecollection RBAC) ([cc0f1b5](https://github.com/sislelabs/kuso/commit/cc0f1b5af305984feae20c58e97881b6be835b29))

## [0.17.20] — 2026-05-29

### 🐛 Bug Fixes
- Fix: env-unset data loss, ghcr tag pagination, updater image fallback, env-scoped domains CLI ([c255bdc](https://github.com/sislelabs/kuso/commit/c255bdcf430dedc1762a36a5cd1e117d457de6c8))

## [0.17.19] — 2026-05-29

### 🐛 Bug Fixes
- Fix(domains): `kuso domains add` propagates to the production env (ingress + cert) ([4000a98](https://github.com/sislelabs/kuso/commit/4000a98fbd262a2282c82b207dfdafe132619e39))

## [0.17.17] — 2026-05-29

### 🐛 Bug Fixes
- Fix(projects): empty subscription persists + project delete cleans orphaned secrets ([0cbce7f](https://github.com/sislelabs/kuso/commit/0cbce7fbd49a42e69d629c1d66d370737c9cb515))

## [0.17.16] — 2026-05-29

### 🐛 Bug Fixes
- Fix(addons): stop perpetual helm-operator reconcile churn + gate release-hook promotion ([f86205b](https://github.com/sislelabs/kuso/commit/f86205b745f7474844660e2f2b11d3fcd799ca4f))

## [0.17.15] — 2026-05-29

### Other
- Revert(web): drop per-env Secrets section from Variables editor ([cae09b9](https://github.com/sislelabs/kuso/commit/cae09b91da6819f417fc956d6bd5737f8602c3c6))

## [0.17.14] — 2026-05-29

### ✨ Features
- Feat(web): per-env secrets are editable; subscribed keys count as set ([efd1730](https://github.com/sislelabs/kuso/commit/efd173030d119d8082732b87d05cc0182fb4a3c1))

## [0.17.13] — 2026-05-29

### ✨ Features
- Feat(web/server): show per-env secrets in Variables tab + Command propagation ([434611f](https://github.com/sislelabs/kuso/commit/434611f590eda4bef4e5bafedf6def7fb633c63e))

## [0.17.12] — 2026-05-29

### 🐛 Bug Fixes
- Fix(projects): purge-data must also sweep StatefulSet-generated PVCs ([e3239ba](https://github.com/sislelabs/kuso/commit/e3239bad89132470ed0cd8142327c356c3192c06))

## [0.17.11] — 2026-05-29

### ✨ Features
- Feat(projects): kuso project delete --purge-data ([3da1299](https://github.com/sislelabs/kuso/commit/3da1299768ba29bd7f742c2593c6bb4f69706967))

## [0.17.10] — 2026-05-29

### ✨ Features
- Feat(cli): kuso service set --path / --branch ([4e2de50](https://github.com/sislelabs/kuso/commit/4e2de504cc06db5052b8049343b1236a467c3d04))

## [0.17.9] — 2026-05-29

### 🐛 Bug Fixes
- Fix(api): worker service creation drops FromService field ([ee53d4a](https://github.com/sislelabs/kuso/commit/ee53d4a9e49f622abeae13f7ef3dcbf6394d85ff))

## [0.17.8] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): scope addons via canonical env label, not bespoke marker ([d651fec](https://github.com/sislelabs/kuso/commit/d651fecbce6a7c7bd2c059f260863870cc9461ca))

## [0.17.7] — 2026-05-29

### ✨ Features
- Feat(cli): kuso run --follow; fix(previews): drop service-name guessing ([633ade5](https://github.com/sislelabs/kuso/commit/633ade51ab34879a9330721c358d3387801efb7a))

## [0.17.6] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): break addon-clone idempotency loop ([d070e4c](https://github.com/sislelabs/kuso/commit/d070e4caf75c6b9c88888fa72579407b94c89654))

## [0.17.5] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): default per-PR Postgres clones to ON ([42dcc33](https://github.com/sislelabs/kuso/commit/42dcc333733296cec1ed2c42803d17604c873d0a))

## [0.17.4] — 2026-05-29

### 🐛 Bug Fixes
- Fix(previews): clone per-env secrets w/ URL rewrite + enable per-PR DB ([793c8da](https://github.com/sislelabs/kuso/commit/793c8da624a6c85f5f93ed0fca5ab81bf0dc942b))

## [0.17.3] — 2026-05-28

### 🐛 Bug Fixes
- Fix(canvas+redeploy): env-aware build labels and branch-correct redeploy ([76d518b](https://github.com/sislelabs/kuso/commit/76d518b2c848ffb021d0ab63d677671f9b1e7053))

## [0.17.2] — 2026-05-28

### 🐛 Bug Fixes
- Fix(previews): default baseEnv to production in legacy mode (B1 audit) ([fac5253](https://github.com/sislelabs/kuso/commit/fac5253407d7b516b92a20cbfe14914460aaad0a))

## [0.17.1] — 2026-05-28

### 🐛 Bug Fixes
- Fix(v0.17.1): secrets locking, missing-key warnings, env-var cascade tests ([81a0693](https://github.com/sislelabs/kuso/commit/81a069355a3971ddd3db3775ad2039694add538e))
- Fix(v0.17.0 audit): subscription wiring, env-scoped refs, canvas accuracy ([97d3d82](https://github.com/sislelabs/kuso/commit/97d3d82de24916130a0aea0074a30d3d1106da07))
- Fix(rollback): env-scoped rollback (B1.1) ([d7272dc](https://github.com/sislelabs/kuso/commit/d7272dc3ab4cb3ae6a7a51fbe0ae87fe1a664bbc))

## [0.17.0] — 2026-05-28

### ✨ Features
- Feat(previews): reviewer page + seed Job + PR-comment integration ([7780126](https://github.com/sislelabs/kuso/commit/7780126d2c080be7b7e69a1bb78bc5b01efe9014))
- Feat(previews): trigger gating + env-var inheritance from base env ([7f0c83b](https://github.com/sislelabs/kuso/commit/7f0c83ba63219d014b78155c35bfd4f005d4f478))

### 🐛 Bug Fixes
- Fix(previews/web): hash-route reviewer page so kuso/web static-export builds ([8d4b146](https://github.com/sislelabs/kuso/commit/8d4b1465a10c4c207bd174e04e1f2ccb44a36527))

## [0.16.27] — 2026-05-28

### 🐛 Bug Fixes
- Fix(propagate): drop env's shared-secret refs when a per-env override exists ([1d75716](https://github.com/sislelabs/kuso/commit/1d757164fd80ae9937c38e99b799746469f7e9ce))

## [0.16.26] — 2026-05-28

### 🐛 Bug Fixes
- Fix(propagate): per-env Secret overrides win over subscribed shared keys ([0243cd9](https://github.com/sislelabs/kuso/commit/0243cd99ba42f9c8f7397043a4d4e2de11c2f39a))

## [0.16.25] — 2026-05-28

### 🐛 Bug Fixes
- Fix(canvas): infer service→service edges from URL-named env keys ([f9ef9b1](https://github.com/sislelabs/kuso/commit/f9ef9b153396b19b84a92a0bc1bf31b9691f75e3))

## [0.16.24] — 2026-05-28

### 🐛 Bug Fixes
- Fix(subscribed-addons): respect project prefix on conn-secret allow-list ([3f628e7](https://github.com/sislelabs/kuso/commit/3f628e73a1ace7c47fed83eb2438dc4813152089))

## [0.16.23] — 2026-05-28

### ✨ Features
- Feat: per-service addon-mount subscription (auto-migrate from legacy) ([89525af](https://github.com/sislelabs/kuso/commit/89525af747589259692fb8e48485db48b16199a8))

## [0.16.22] — 2026-05-28

### 🐛 Bug Fixes
- Fix(propagate): drop leftover shared-secret refs when unsubscribing ([9feb0d3](https://github.com/sislelabs/kuso/commit/9feb0d3ef52a7c8952a1c40a0d92ce29ab6e6556))

## [0.16.21] — 2026-05-28

### 🐛 Bug Fixes
- Fix(ui): projects list sorted alphabetically by name ([6429c95](https://github.com/sislelabs/kuso/commit/6429c9556bd88ccd2080c924d641cc5ff27528ed))

## [0.16.20] — 2026-05-28

### 🐛 Bug Fixes
- Fix(overlay): use env label to match env CR — staging tab no longer shows production URL ([497dcd9](https://github.com/sislelabs/kuso/commit/497dcd92edc3a9078480b8424086c52bc45123dd))

## [0.16.19] — 2026-05-28

### ✨ Features
- Feat: per-env custom domains (server-side) + fix auto-host for user baseDomain ([83af977](https://github.com/sislelabs/kuso/commit/83af977e63a611bb8482c9f6633663706adc2d0b))

### 🐛 Bug Fixes
- Fix(ui): NetworkingSection binds to env-scoped custom domains ([a7da957](https://github.com/sislelabs/kuso/commit/a7da957ea83f4739ce4119fa6506c140e2d55a33))

## [0.16.18] — 2026-05-28

### 🐛 Bug Fixes
- Fix: always-visible canvas footer, per-env auto-domain, drift superset, eye-toggle dirty ([f0b5e91](https://github.com/sislelabs/kuso/commit/f0b5e917b9e32d9b4c34123b8f0222123e85983c))

## [0.16.17] — 2026-05-28

### 🐛 Bug Fixes
- Fix(propagate/canvas): preserve shadow overrides; canvas prefers production env ([19eba22](https://github.com/sislelabs/kuso/commit/19eba225a509a0c7fa12b7f05681a8aac6c9305e))

## [0.16.16] — 2026-05-28

### 🐛 Bug Fixes
- Fix(propagate): preserve per-env envVar overrides; fix overlay URL ([3a041ae](https://github.com/sislelabs/kuso/commit/3a041ae4250ebd000798e5a016135d6171da575d))
- Fix(crd): allow project-shared/instance-shared secrets in valueFrom.secretKeyRef ([fae6355](https://github.com/sislelabs/kuso/commit/fae635578bc6983b188c8317c8272493f6cede3e))

## [0.16.15] — 2026-05-28

### 🐛 Bug Fixes
- Fix(kube): bump default QPS/burst — propagation was rate-limited to 0 ([97ac356](https://github.com/sislelabs/kuso/commit/97ac3564a90ef9956ae1c8b1734500acecd11b16))

## [0.16.14] — 2026-05-28

### Other
- Debug: log env-propagation walk + per-env outcome ([04abfe5](https://github.com/sislelabs/kuso/commit/04abfe5a21e4972ef4e7171e8c6b3e033fe4ecff))

## [0.16.13] — 2026-05-28

### 🐛 Bug Fixes
- Fix(ui): chip toggle silently no-op'd — api() double-stringified the body ([5107577](https://github.com/sislelabs/kuso/commit/5107577e8431904a741682a0ce5ae5c20819c15f))

## [0.16.12] — 2026-05-28

### 🐛 Bug Fixes
- Fix(migration): use short service name for GetService/lockService ([8395600](https://github.com/sislelabs/kuso/commit/839560036cccf4eaa46aab58c4c6ee8087a3835b))

## [0.16.11] — 2026-05-28

### ✨ Features
- Feat: remove legacy mode for shared-secret subscription; auto-migrate on startup ([ab48328](https://github.com/sislelabs/kuso/commit/ab48328f9f2146a959fd8eb897ff3b9df7196717))

## [0.16.10] — 2026-05-28

### ✨ Features
- Feat: per-service opt-in subscription for project + instance shared secrets ([f30f9fa](https://github.com/sislelabs/kuso/commit/f30f9fa3074ae83241e320269d7a2cff88239559))
- Feat(crd): KusoService.spec.sharedEnvKeys + Env mirror (no behavior change yet) ([a9c45a2](https://github.com/sislelabs/kuso/commit/a9c45a2995379cc64b54d5a224edac135e7a04b1))

### 🐛 Bug Fixes
- Fix(ui): non-prod banner padding + canvas stops drawing implicit addon edges ([7db78f6](https://github.com/sislelabs/kuso/commit/7db78f6d0a52b7f1313589c021c3f3259aa3e481))

## [0.16.9] — 2026-05-28

### ✨ Features
- Feat(addon): opt-in WebUI proxy + dashboard chip for mailpit/nats consoles ([9ffdb3c](https://github.com/sislelabs/kuso/commit/9ffdb3c869dce20633f0f94dd4c6005be8922a16))

### 🐛 Bug Fixes
- Fix(cron): use curlimages/curl for kind=http probes (was missing curl) ([9720d0e](https://github.com/sislelabs/kuso/commit/9720d0ed91c73e926a58c603c5773a263501c131))

### 📝 Docs
- Docs: clarify per-env override path for build-time-inlined frontend envs ([80ee524](https://github.com/sislelabs/kuso/commit/80ee52450f62a25d545e7b764a7a8f6691b7199a))
- Docs: how to handle NEXT_PUBLIC_* (build-time-inlined) frontend envs ([b9a4d56](https://github.com/sislelabs/kuso/commit/b9a4d56d663fcf154aaccb2c757e2c0626caba19))

## [0.16.8] — 2026-05-28

### 🐛 Bug Fixes
- Fix: prevent worker ingresses + bound rollout history ([b698dbd](https://github.com/sislelabs/kuso/commit/b698dbdc29acc4580d26e2b0dac6725231a62ca1))

## [0.16.7] — 2026-05-28

### 🐛 Bug Fixes
- Fix(install): bump fs.inotify limits to avoid silent pod failures ([05d2676](https://github.com/sislelabs/kuso/commit/05d267664a93f52d9ef5ae2425925ec60cb35f5f))

## [0.16.6] — 2026-05-27

### 🐛 Bug Fixes
- Fix(env): custom envs get own hosts; chart prunes stale tlsHosts (#5) ([9bf320f](https://github.com/sislelabs/kuso/commit/9bf320f210fb6abfab32a6654a7101ef3c7fed7c))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (from v0.16.5 ship) ([98cfb8a](https://github.com/sislelabs/kuso/commit/98cfb8aa64264520586f0ffae339d5a96848bc8d))

## [0.16.5] — 2026-05-27

### 🐛 Bug Fixes
- Fix(web): project-shared addons render under every env tab (#4) ([25a79cb](https://github.com/sislelabs/kuso/commit/25a79cb2ec300107e6e0513ef5909a1b983073af))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (from v0.16.4 ship) ([3b2e93e](https://github.com/sislelabs/kuso/commit/3b2e93ee1d83a87de6a48e019532373bd48bca18))

## [0.16.4] — 2026-05-27

### 🐛 Bug Fixes
- Fix: node-bootstrap and addon defaults — TLS pg, NATS auth, worker fromService (#3) ([065a0ca](https://github.com/sislelabs/kuso/commit/065a0ca487cf1e9da59da704319dc3dbdf144a21))

## [0.16.3] — 2026-05-27

### 🐛 Bug Fixes
- Fix(crd): add 'image' to KusoService.spec.runtime enum ([f35dfca](https://github.com/sislelabs/kuso/commit/f35dfcae41bc66e070b1551f2774c47dad9bd21b))

### 📝 Docs
- Docs(skill): refresh kuso skill for v0.16.x ([807cc15](https://github.com/sislelabs/kuso/commit/807cc1521d61239c94f0cc135cde126a0880c999))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries ([9b72e47](https://github.com/sislelabs/kuso/commit/9b72e47e88a5bb264ab75960d9c935173eb6f1b9))

## [0.16.2] — 2026-05-27

### 🐛 Bug Fixes
- Fix(env): KusoEnvironmentSpec.ReplicaCount is *int — same omitempty bug ([8ca0bb5](https://github.com/sislelabs/kuso/commit/8ca0bb5df41dfeb4ec3e97c76bd6e39c6d9b6326))

## [0.16.1] — 2026-05-27

### 🐛 Bug Fixes
- Fix(scale): KusoScaleSpec.Min is *int — omitempty was dropping min=0 ([2eb6771](https://github.com/sislelabs/kuso/commit/2eb6771c2e1152b5e6275cf210572d8f3f73bb2e))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries ([e1aa859](https://github.com/sislelabs/kuso/commit/e1aa8599b61c296f12c16dd349b5f9f17c73f470))

## [0.16.0] — 2026-05-27

### ✨ Features
- Feat(crons): cronwatch.Watcher dispatches per-cron onFailure webhook ([7987d95](https://github.com/sislelabs/kuso/commit/7987d9596b302db4b70cc94dfcb9a27c10c9d92c))
- Feat(sleep): wakeOn.excludePaths keeps callback paths warm ([1dc06f7](https://github.com/sislelabs/kuso/commit/1dc06f7ed293e1c26b5716dce9bea32adaca809c))
- Feat(backups): external Postgres backup branch (PlanetScale / Neon / RDS) ([b55f388](https://github.com/sislelabs/kuso/commit/b55f388fdb00e785826239dc04d7dca2ac209e3b))
- Feat(release): KusoService.spec.release.command — Heroku-style hook ([ac30b83](https://github.com/sislelabs/kuso/commit/ac30b83ab4720baddec9da8cc664f70bbb7a8e97))
- Feat(addons): NATS JetStream HA — 3-replica clustered StatefulSet ([4bb6052](https://github.com/sislelabs/kuso/commit/4bb605282804c55e5000ac340002e5db5ac98e4e))
- Feat(addons): Redis + S3/MinIO scheduled backups to cluster S3 ([42dbf75](https://github.com/sislelabs/kuso/commit/42dbf75610fc23f649de9bd1b8ff6402eb68e0fa))
- Feat(crons): KusoCron.spec.onFailure CRD field (webhook + HMAC) ([0bbc670](https://github.com/sislelabs/kuso/commit/0bbc670d30a2642a6cf754968d78013e8244e51d))

### 📝 Docs
- Docs(plan): v0.16.0 — Gadgets migration readiness ([4155546](https://github.com/sislelabs/kuso/commit/4155546c04b320c87576f5d83f3330330ac3db3b))
- Docs(specs): release hooks, wildcard certs, Loki log-sink designs ([f32561f](https://github.com/sislelabs/kuso/commit/f32561fb25670e172d03acd6e3aa8e44fd2f7ae2))
- Docs(sleep): warn against enabling sleep on webhook/callback services ([31729ae](https://github.com/sislelabs/kuso/commit/31729ae35910b783c405b1036f46a92811be316e))

### 🧹 Chores
- Chore: archive promoted CHANGELOG entries (v0.9.42-v0.9.47) ([6e5db69](https://github.com/sislelabs/kuso/commit/6e5db69406a953bcfd6ee82fc7a3cf84883234d3))

## [0.14.1] — 2026-05-23

### ✨ Features
- Feat(canvas): add cron / run command entries to service right-click menu ([e9a0c7e](https://github.com/sislelabs/kuso/commit/e9a0c7e34edc3b5d08fb94475178a90223e98676))

## [0.14.0] — 2026-05-23

### ✨ Features
- Feat(env): unit C — ref-picker type-ahead + first-deploy coachmark ([38130ea](https://github.com/sislelabs/kuso/commit/38130ea25d7249568c14e77ea2cd196651859515))
- Feat(overlay): unit B — data-driven Crons/Runs tab visibility ([ab77080](https://github.com/sislelabs/kuso/commit/ab77080fae32806d5ba957c32e1e4f88a6840961))
- Feat(failures): unit A — server-side failure classifier + bell deep-links ([edebde1](https://github.com/sislelabs/kuso/commit/edebde193ae568f38691960fb8b6bbda6d129973))

### 📝 Docs
- Docs: spec for UX deep-dive top-5 fix bundle ([a859fdc](https://github.com/sislelabs/kuso/commit/a859fdceea1bf2924368df1730787f6582d6d601))

## [0.13.18] — 2026-05-23

### ✨ Features
- Feat(web): surface public-TCP state on the addon Connection card ([51f5d26](https://github.com/sislelabs/kuso/commit/51f5d2656a6881da2c0eafb120574a1f6a4d9c37))

## [0.13.17] — 2026-05-23

### ✨ Features
- Feat(web): UI toggle for the addon Public TCP endpoint ([b3f368d](https://github.com/sislelabs/kuso/commit/b3f368d0a949ef075bb31d935ec2ab4286ed0a75))

## [0.13.16] — 2026-05-23

### ✨ Features
- Feat(addons): opt-in public TCP endpoint (admin-gated) ([8e5a858](https://github.com/sislelabs/kuso/commit/8e5a858708e18a8a7e78f12f72ff78e788cdfad8))
- Feat: kuso db port-forward / db connect — local tunnels to addons ([61405c8](https://github.com/sislelabs/kuso/commit/61405c8aad8f46a594ad157bde972825275c48c9))

## [0.13.14] — 2026-05-21

### 🐛 Bug Fixes
- Fix(addons): addon-add wires conn secret into existing services (closes watch-cache race) ([d5d150c](https://github.com/sislelabs/kuso/commit/d5d150ca71dec55dd4a53818cf3efc6a761adef5))
- Fix(addons): refreshEnvSecrets accepts explicit conn secrets ([e4002fe](https://github.com/sislelabs/kuso/commit/e4002fe8cf7b2e002b243eb9e24798570eb2fbf6))
- Fix(canvas): draw service→service edges for in-cluster DNS refs ([3181a04](https://github.com/sislelabs/kuso/commit/3181a046922a0bd281e81160c186c7b9ed49592e))

### 📝 Docs
- Docs: addon-add conn-secret race fix implementation plan ([5c54a74](https://github.com/sislelabs/kuso/commit/5c54a7429190dc06db183eecc50c9bc6103fb30d))
- Docs: addon-add conn-secret read-after-write race fix design ([5217b52](https://github.com/sislelabs/kuso/commit/5217b522c67f483b1edf3d4243a786f4bee45937))

### 🧹 Chores
- Chore: archive older changelog entries ([3d61102](https://github.com/sislelabs/kuso/commit/3d61102bcc87845068efca54391ada280fd20c2b))

## [0.13.13] — 2026-05-21

### ✨ Features
- Feat(web): blast-radius warnings on service config changes ([b05ddfe](https://github.com/sislelabs/kuso/commit/b05ddfe21cc8983f85ef27829ab72f2979a45fe5))
- Feat: browser terminal — interactive pod shell in the web UI ([2010779](https://github.com/sislelabs/kuso/commit/2010779416db28a8e31ac8ff857ed285197306b7))
- Feat(notify): Slack, Mattermost, Telegram, Pushover, Email channels ([039094d](https://github.com/sislelabs/kuso/commit/039094daaa693e68e49aeb08f6cbfc26787b73c1))
- Feat(github): apply kuso.yaml on push via GitHub Contents API ([1e80d0e](https://github.com/sislelabs/kuso/commit/1e80d0e7f78b512a9f275d37938f92a1389a9ea0))
- Feat(crd): KusoProject.spec.configAsCode.enabled ([e3ff9e6](https://github.com/sislelabs/kuso/commit/e3ff9e6fb7a052fc62d460d7e90ea318636c8041))
- Feat(web): config-as-code tab on the project view ([335fc17](https://github.com/sislelabs/kuso/commit/335fc178097cfc4d46bf020559e501f75f1ebaf6))
- Feat(cli): kuso apply and kuso project export ([a99f9d6](https://github.com/sislelabs/kuso/commit/a99f9d66e9ee494be92e8d1fbc8ad7dda0baef8b))
- Feat(http): GET /api/projects/{p}/spec export; wire crons into reconciler ([4fa233b](https://github.com/sislelabs/kuso/commit/4fa233b5a30b5313111a7d197c3e0ee9ef50ecad))
- Feat(spec): export live project state to kuso.yaml ([d71f42b](https://github.com/sislelabs/kuso/commit/d71f42b0f066643dda3a176adde37c9fba507acc))
- Feat(spec): reconciler applies full field set + crons ([21706ff](https://github.com/sislelabs/kuso/commit/21706ff75cd74a980ab547352dcbf091256e2431))
- Feat(spec): cron request mapping helpers for apply ([448a6cd](https://github.com/sislelabs/kuso/commit/448a6cd5d51a3412bc6f655438634916139ff342))
- Feat(spec): plan diffs crons and gates deletes behind prune ([4858c1f](https://github.com/sislelabs/kuso/commit/4858c1f439bc177d1fd5d973bb0c934545276705))
- Feat(spec): full-parity kuso.yaml schema (apiVersion, prune, crons) ([1d5a2bf](https://github.com/sislelabs/kuso/commit/1d5a2bf45ffa03983f1da2729e96650b2ce8d6a0))

### 🐛 Bug Fixes
- Fix(builds): worker-runtime services no longer 500 on build trigger ([5c062dc](https://github.com/sislelabs/kuso/commit/5c062dc117b34adebc2aa68275340604fdd1f77f))
- Fix(web): env-var diff no longer shows phantom changes for refs ([b603769](https://github.com/sislelabs/kuso/commit/b60376947e1e8043e65a416f885dd57d26fc3435))
- Fix(config-as-code): address code-review findings ([76e0421](https://github.com/sislelabs/kuso/commit/76e0421ef7d96212f5dd2019ddb41ede0e5527e9))
- Fix(cli): import help text references export-archive after rename ([ae71045](https://github.com/sislelabs/kuso/commit/ae71045ae85ea2fc63159b3e2552476def936e9c))

### 📝 Docs
- Docs: specs for TCP proxy, Postgres PITR, build vuln scanning ([af70854](https://github.com/sislelabs/kuso/commit/af70854d1951af113bfb92fb6139bb40ab92b58e))
- Docs: implementation plan for config-as-code (kuso.yaml) ([893e6aa](https://github.com/sislelabs/kuso/commit/893e6aaacc2538dc2053d1c6d45eea0a3fd155df))
- Docs: config-as-code spec — fetch kuso.yaml via GitHub Contents API ([1a2dadc](https://github.com/sislelabs/kuso/commit/1a2dadce674637e5d9ab799db8fceba526126a4e))
- Docs: spec for config-as-code (kuso.yaml) ([0e7b9a6](https://github.com/sislelabs/kuso/commit/0e7b9a66798f10f5ade4bb7401c0632ae68e37f5))

### 🔨 Refactors
- Refactor(github): parse kuso.yaml once in applyConfigFromRepo ([c00088d](https://github.com/sislelabs/kuso/commit/c00088ded25dab7bd0f4d7da7a50457370669c83))

## [0.13.12] — 2026-05-20

### ✨ Features
- Feat(kube): add ServiceSecretName and EnvSecretName helpers ([d278bfc](https://github.com/sislelabs/kuso/commit/d278bfc8d16a7977a17b52245a39fc442867016a))

### 🐛 Bug Fixes
- Fix(addons): keep per-service and per-env secrets in envFromSecrets fan-out ([40ff006](https://github.com/sislelabs/kuso/commit/40ff0066c6bc4968f372293b02220ea60874409d))

### 📝 Docs
- Docs: envFromSecrets per-service/per-env drop fix implementation plan ([649dcd1](https://github.com/sislelabs/kuso/commit/649dcd13662ae943c8f2da1fa30268a72dc0e900))
- Docs: envFromSecrets per-service/per-env drop fix design spec ([745eab3](https://github.com/sislelabs/kuso/commit/745eab333ab862d1da23066e6b281244deba87be))

### 🔨 Refactors
- Refactor(secrets): delegate Name to kube secret-name helpers ([e75b138](https://github.com/sislelabs/kuso/commit/e75b1382d8bfbf0f5b58a0ab59fd4a42cbcd6cd5))

### 🧪 Tests
- Test(addons): assert fan-out keeps per-service and per-env secrets ([d05a059](https://github.com/sislelabs/kuso/commit/d05a059bbf5c941f8f12becb9bcbbcf2ff6bb903))
- Test(kube): cover ServiceSecretName and EnvSecretName ([d1b99a5](https://github.com/sislelabs/kuso/commit/d1b99a5d3dcb98b13ceca932c99b63422f138dd8))

### 🧹 Chores
- Chore: archive older changelog entries ([fd726e2](https://github.com/sislelabs/kuso/commit/fd726e2261609f5a1d3399de055f208dd2059901))

## [0.13.11] — 2026-05-20

### ✨ Features
- Feat(kube): add SharedSecretNames helper for envFromSecrets ([9db9435](https://github.com/sislelabs/kuso/commit/9db9435dc2c0e026018bf3b6fc659dee1fdacfe3))

### 🐛 Bug Fixes
- Fix(addons): keep shared secrets in envFromSecrets fan-out ([f3adede](https://github.com/sislelabs/kuso/commit/f3adede997506cd3ac55e06e926e9a0f5e2d57e1))

### 📝 Docs
- Docs: envFromSecrets shared-secret drop fix implementation plan ([0131ed0](https://github.com/sislelabs/kuso/commit/0131ed0138a5538d475ac093c1b54bd9e8694b75))
- Docs: envFromSecrets shared-secret drop fix design spec ([bb5c281](https://github.com/sislelabs/kuso/commit/bb5c2810f8e148eaf25a27ed21db8b2dd90db8a8))

### 🔨 Refactors
- Refactor(github): build preview envFromSecrets via kube.SharedSecretNames ([a965724](https://github.com/sislelabs/kuso/commit/a965724bd956be827705956ed6139afe4ce802af))
- Refactor(projects): build envFromSecrets via kube.SharedSecretNames ([8998e4b](https://github.com/sislelabs/kuso/commit/8998e4bea6a8fa13e8d1873672aae565f3a42674))

### 🧪 Tests
- Test(addons): assert fan-out keeps shared secrets in envFromSecrets ([e9a7f71](https://github.com/sislelabs/kuso/commit/e9a7f7143de7fda1efd29379995107fe150ed00c))
- Test(kube): cover SharedSecretNames ([ce372c2](https://github.com/sislelabs/kuso/commit/ce372c2c9b5f3524332eb1a6241adc6e86406519))

### 🧹 Chores
- Chore: archive older changelog entries ([3bb4bc4](https://github.com/sislelabs/kuso/commit/3bb4bc494eeb1dfd4fbca19054d98f6fe6fe7a43))

## [0.13.10] — 2026-05-20

### ✨ Features
- Feat(cli): add --private-egress flag to service set ([3f06e03](https://github.com/sislelabs/kuso/commit/3f06e032c7dfa6733d40acba1cf3ad8cb24e1edb))
- Feat(crd): add privateEgress to KusoService and KusoEnvironment schemas ([9cf6728](https://github.com/sislelabs/kuso/commit/9cf6728995c5bb85e38d6a2f8f7e3c227ea6bb46))
- Feat(chart): stamp public-egress pod label unless privateEgress set ([7810988](https://github.com/sislelabs/kuso/commit/78109885d166540247ae39cac93f698b86ad9eb6))
- Feat(services): wire PrivateEgress through PatchService and env creation ([d8bb14f](https://github.com/sislelabs/kuso/commit/d8bb14ff1a3bc6614fbc905b5fb258230936ac98))
- Feat(propagate): mirror PrivateEgress onto env CRs ([550fe67](https://github.com/sislelabs/kuso/commit/550fe676964a4e0b662dc6fd7da8f45df54c44f3))
- Feat(types): add PrivateEgress to KusoService and KusoEnvironment specs ([56ccb55](https://github.com/sislelabs/kuso/commit/56ccb55e802360c88ac85b653f39bc299932866c))

### 📝 Docs
- Docs: public-egress fix implementation plan ([f3080bc](https://github.com/sislelabs/kuso/commit/f3080bc29b0a76d49448259991b1208fb93849a6))
- Docs: public-egress fix design spec ([3ca1b02](https://github.com/sislelabs/kuso/commit/3ca1b02c881a17cb9e708ffe45741e2d3bf46211))

### 🧪 Tests
- Test(chart): cover public-egress label in kusoenvironment render ([c973ee9](https://github.com/sislelabs/kuso/commit/c973ee9b5e29f25f3f00d0ca0d26f27c7d69b905))
- Test(propagate): cover PrivateEgress service→env propagation ([11bd6f5](https://github.com/sislelabs/kuso/commit/11bd6f5a04461039e96a48d349358e2d875bd1f7))

### 🧹 Chores
- Chore: archive older changelog entries ([207f7ca](https://github.com/sislelabs/kuso/commit/207f7cafb400139be5090c61caa267a9cbb78c41))
- Chore: gitignore .worktrees/ ([a28d4ed](https://github.com/sislelabs/kuso/commit/a28d4edaf413ea400544e999ece446d3591aa269))

## [0.13.9] — 2026-05-20

### 🐛 Bug Fixes
- Fix(chart): always emit POOLER_* conn keys, empty when disabled ([659e4d1](https://github.com/sislelabs/kuso/commit/659e4d1e1c179ab18cc87c4674ebaaa4c52a3c13))

## [0.13.8] — 2026-05-20

### 🐛 Bug Fixes
- Fix(chart): pooler must use scram-sha-256, not md5 ([d31f1c6](https://github.com/sislelabs/kuso/commit/d31f1c69bd56779264472e9fa604b8c7c32ce434))

## [0.13.7] — 2026-05-20

### ✨ Features
- Feat(web): pooler toggle in addon configuration settings ([83dda5a](https://github.com/sislelabs/kuso/commit/83dda5a8fbce714914827b53b4301bcfe9d9d8ee))
- Feat(web): add pooler to KusoAddonSpec and UpdateAddonBody types ([4e6ed4a](https://github.com/sislelabs/kuso/commit/4e6ed4aff78456f57476aafca8ff4ce8556dc32f))
- Feat(http): wire pooler field through addon create/update handlers ([4572f52](https://github.com/sislelabs/kuso/commit/4572f52e434110a608aeee7391c744a1b3c777df))
- Feat(addons): apply spec.pooler in Add and Update ([cef0493](https://github.com/sislelabs/kuso/commit/cef04936ff2eb25561eb8825ae240e0cb1384ef7))
- Feat(apiv1): add pooler field to addon create/update requests ([6d6d5cc](https://github.com/sislelabs/kuso/commit/6d6d5ccf9bd4b8b0ab1eb65aa4a64d03a5ac85c3))
- Feat: add KusoAddonPooler to KusoAddonSpec ([7c51be7](https://github.com/sislelabs/kuso/commit/7c51be7a14790861cfd55accb20415d20f9706b9))
- Feat(chart): CNPG Pooler + POOLER_* conn keys for HA postgres addon ([3db1db2](https://github.com/sislelabs/kuso/commit/3db1db230d15616a6b972636b65e38c490ebc662))
- Feat(chart): single-node PgBouncer template for postgres addon ([4f109c7](https://github.com/sislelabs/kuso/commit/4f109c7b1d6a015c68885e6a6ea23c96a4fd3e85))
- Feat(chart): add pooler.enabled default to kusoaddon values ([c8cf76d](https://github.com/sislelabs/kuso/commit/c8cf76d1c6da53a6a743eab153960a38872f42f2))
- Feat(crd): add spec.pooler.enabled to KusoAddon ([d7c585f](https://github.com/sislelabs/kuso/commit/d7c585fe1050ada4817d72fa710a21b681c9f4ec))
- Feat(postgres): default kuso-postgres to 1 instance, HA opt-in ([32131d6](https://github.com/sislelabs/kuso/commit/32131d655f100c925925a9dd083b890a5f065ebc))

### 🐛 Bug Fixes
- Fix(chart): address pooler code-review findings ([91af22b](https://github.com/sislelabs/kuso/commit/91af22be28b75695c27e5184000679f3fb5c2182))

### 📝 Docs
- Docs: implementation plan for opt-in addon PgBouncer ([f5f0725](https://github.com/sislelabs/kuso/commit/f5f0725ff90cd35190ad7e99776cd74d025c95eb))
- Docs: spec for opt-in PgBouncer on addon Postgres ([3713bdb](https://github.com/sislelabs/kuso/commit/3713bdb378a9cc67d8b6fbfd32451f53ba3d0370))

### 🧪 Tests
- Test: refresh kusoaddons CRD schema golden for spec.pooler ([36a8004](https://github.com/sislelabs/kuso/commit/36a8004e4fd9b1b348078aa65c88ea9c9f2a9f7a))

## [0.13.6] — 2026-05-18

### ✨ Features
- Feat: run log viewer, outbox health badge, per-project usage rollup ([f368fcc](https://github.com/sislelabs/kuso/commit/f368fccf83a9c80bc01eacac5dc0e8b0d337759c))

### 📝 Docs
- Docs: AGENT_SMOKE_TEST.md — standardised end-to-end protocol ([8ff43ce](https://github.com/sislelabs/kuso/commit/8ff43ce865acffabf141efffb43e7556fd7720ec))

## [0.13.5] — 2026-05-18

### 🐛 Bug Fixes
- Fix(networkpolicy): allow traefik + cert-manager from their own namespaces ([55d91f8](https://github.com/sislelabs/kuso/commit/55d91f87bf992dcc471f651f42e03339d8c281b3))

## [0.13.4] — 2026-05-18

### 🐛 Bug Fixes
- Fix(networkpolicy): build pods can reach buildkit + github ([b0d858c](https://github.com/sislelabs/kuso/commit/b0d858c6bb606010f278a94870b844643b8dfc1a))

## [0.13.3] — 2026-05-18

### 🐛 Bug Fixes
- Fix(notify): outbox SQL UPDATEs go through *Tx, not *sql.Tx ([d442800](https://github.com/sislelabs/kuso/commit/d442800bf82db397e5686213319360b07c63d3ec))

## [0.13.2] — 2026-05-18

### 🐛 Bug Fixes
- Fix(runs): live-smoke regressions before v0.13.1 went out ([5ac0a5f](https://github.com/sislelabs/kuso/commit/5ac0a5f32b95d705991d870bb6e80f38594d3919))
- Fix(pgbouncer): make userlist world-readable so the pooler can auth ([1dc1855](https://github.com/sislelabs/kuso/commit/1dc18557f1afd1123df5a3e0f9f15ca66efb244d))

## [0.13.1] — 2026-05-18

### 🐛 Bug Fixes
- Fix: post-review P0/P1 cleanup before live ship ([a11f455](https://github.com/sislelabs/kuso/commit/a11f4552792e55fe832f10121debc4c2b45104d7))

## [0.13.0] — 2026-05-18

### Other
- Ux: settings grouping, rollback chip, deployments split, changelog cap ([81ae3ae](https://github.com/sislelabs/kuso/commit/81ae3ae322e9bff3bafbe6225ae82a3336574555))

### ⚡ Performance
- Perf(kube): node informer for nodewatch + nodemetrics ([2a6eac8](https://github.com/sislelabs/kuso/commit/2a6eac891f9b3f7347bf005ae267b5a82199fe0b))

### ✨ Features
- Feat(runs): UI Runs tab in ServiceOverlay ([b2ae0bd](https://github.com/sislelabs/kuso/commit/b2ae0bd607e983d95ea48fc3ca5007cc3ef4c78f))
- Feat(runs): phase-write poller + MCP run tool ([0d9c865](https://github.com/sislelabs/kuso/commit/0d9c8651e1c4759bbe9554b15e9ecc1f3284dc65))
- Feat(runs): KusoRun CR for one-shot task pods ([d4393ee](https://github.com/sislelabs/kuso/commit/d4393eef2baf0f7ed35e456340e4ad4033d68fec))
- Feat(security): default-on NetworkPolicy for project namespaces ([7d40ccb](https://github.com/sislelabs/kuso/commit/7d40ccb6ae14b137fb4d4985c18561ae8288537a))
- Feat(builds): dry-run mode — compile without push or promote ([528efbe](https://github.com/sislelabs/kuso/commit/528efbec84737c1d9dd1d630081b6bd0dd979ca0))
- Feat(usage): cluster cost rollup page + /api/usage ([494496d](https://github.com/sislelabs/kuso/commit/494496d7f0e57b557aec86b617f31c8122236004))
- Feat(mcp): plan verb — dry-run apply for agents ([d6e1920](https://github.com/sislelabs/kuso/commit/d6e192048d642f4ad8a03a41051937b7d7893c07))
- Feat(db): opt-in daily partitioning for LogLine ([7d0ec16](https://github.com/sislelabs/kuso/commit/7d0ec16be695301855fee1574934ad51f87e38b7))
- Feat(notify): durable webhook delivery via NotificationOutbox ([d8be13d](https://github.com/sislelabs/kuso/commit/d8be13deb414461736ac2524f9321d46a70bf65e))
- Feat(deploy): PgBouncer transaction pooler in front of CNPG ([a96fb25](https://github.com/sislelabs/kuso/commit/a96fb25690d28834227f5366ba888ea26196e36d))
- Feat(instancepg): periodic health probe surfaces unhealthy phase ([4641a0e](https://github.com/sislelabs/kuso/commit/4641a0e159cea1265f1f5d308a3d5959620b81aa))

### 🐛 Bug Fixes
- Fix(ui): visibility toggle knob no longer overruns the label ([16944ba](https://github.com/sislelabs/kuso/commit/16944babd7640d0fe54d78e499268108560bc04b))
- Fix(sec): scope kuso-server secrets per-ns + instancepg ssl + leader gate ([a70c226](https://github.com/sislelabs/kuso/commit/a70c22619f119691c8d590bbe41a09e74f4f16e3))

### 📝 Docs
- Docs(work-plan): mark Phase 6 status + per-feature deferrals ([d2aebb2](https://github.com/sislelabs/kuso/commit/d2aebb2755113c5013c0c044429125ccc9cfcad0))

### 🔨 Refactors
- Refactor: split builds.go + projects.Service interface seam ([7843de5](https://github.com/sislelabs/kuso/commit/7843de5818d0b7ebf61600c9c7f1d0f7fa700173))

### 🧹 Chores
- Chore(previewdb): document instance-pg clone gap ([b37c785](https://github.com/sislelabs/kuso/commit/b37c78519a17b8fb7b89c552ca6246cedded123b))
- Chore(docs): drop internal review + planning docs ([2fae280](https://github.com/sislelabs/kuso/commit/2fae280d2384eca31e78a4ca61b6dfc988829bbf))

## [0.12.1] — 2026-05-18

### ✨ Features
- Feat(cli): kuso instance-pg subcommands; fix: NotFound is not an error ([a0d3de7](https://github.com/sislelabs/kuso/commit/a0d3de761ed23250b49e01b1444d7408378d5046))

## [0.12.0] — 2026-05-18

### ✨ Features
- Feat(ui): /settings/database — first-class cluster Postgres page ([8c792ac](https://github.com/sislelabs/kuso/commit/8c792ac6e948b5f179314aa21830d24e795f29ce))
- Feat(instance-pg): cluster-shared Postgres as a first-class service ([e288dee](https://github.com/sislelabs/kuso/commit/e288dee94e5ff6b2e4714bac51ff08bb6423b776))

## [0.11.6] — 2026-05-16

### 🐛 Bug Fixes
- Fix(notify, ui): synthetic-ref + Site link + bell-feed clear ([85101d7](https://github.com/sislelabs/kuso/commit/85101d72b76a4a27d04ae2990190fe4aeb22f9be))
- Fix(secrets): detect shadow conflicts at write time ([d35981b](https://github.com/sislelabs/kuso/commit/d35981b6805b8d9a333c7450878d3a0d798db5d9))
- Fix(release.sh): auto-recover from tag wedge + publish GH release ([26b454f](https://github.com/sislelabs/kuso/commit/26b454f4e8cff61623b8c887333f196c0c1dda5e))

## [0.11.5] — 2026-05-16

### 🐛 Bug Fixes
- Fix(projects): card click reliably nav into kuso ([bc18c68](https://github.com/sislelabs/kuso/commit/bc18c68ccd0d796bd1a459534b80f56fac116957))

## [0.11.4] — 2026-05-15

### ✨ Features
- Feat(notify): rich Discord cards across build/pod/node events ([f5200aa](https://github.com/sislelabs/kuso/commit/f5200aa0ca5ed7488deb8753ba6a693b328d0378))

### 🐛 Bug Fixes
- Fix(logs): coalesce continuation lines so multi-line tracebacks stay readable ([c1db65e](https://github.com/sislelabs/kuso/commit/c1db65ed033791efce9f9723e089b971cb5b3518))
- Fix(shared-secret): roll dependent envs on set/unset, surface count in CLI ([6e2dee6](https://github.com/sislelabs/kuso/commit/6e2dee6c425221688a3f98b5bab92c414d3ad43c))
- Fix(varrefs): ${{ svc.URL }} resolves to the actual kube Service name ([bc2273f](https://github.com/sislelabs/kuso/commit/bc2273fc67b7f222d083f42a51d4640a17fd4a08))

## [0.11.3] — 2026-05-15

### ✨ Features
- Feat(projects): per-card CPU/RAM rollup + rewired card links ([66509be](https://github.com/sislelabs/kuso/commit/66509be319eeb950193f4d7d353e5e4220483eea))

### 🐛 Bug Fixes
- Fix(notify): absolutify embed URLs so Discord stops 400ing ([9ecbe9b](https://github.com/sislelabs/kuso/commit/9ecbe9b77fe158fdfa1d83505fb6dab7ae5fa639))
- Fix(release.sh): use ghcr token-dance in visibility precheck ([0f343e5](https://github.com/sislelabs/kuso/commit/0f343e5d6144100f5e93c21e6bb699fb90f2103a))

## [0.11.2] — 2026-05-15

### 🐛 Bug Fixes
- Fix(crd): reconcile spec.* drift between Go structs and CRD yamls ([0ff34f4](https://github.com/sislelabs/kuso/commit/0ff34f4c59f8de0c9c2c3cf69d4ac69ddce81f7d))
- Fix(rbac): grant kuso-server access to kusoes CRD ([a9ec2a8](https://github.com/sislelabs/kuso/commit/a9ec2a84e7ad97d4e6668f2b54f0f50875c2a20a))
- Fix(rbac): grant kuso-server configmaps:patch/delete + crd:get/create/update/patch ([238239f](https://github.com/sislelabs/kuso/commit/238239fdbc77d142998a95613d75bdc31c86909d))
- Fix(release.sh): fail loudly when a release's images aren't public on ghcr ([b7418b7](https://github.com/sislelabs/kuso/commit/b7418b78a7927afb08a996ac378de82ef2d785d0))

## [0.11.1] — 2026-05-15

### 🐛 Bug Fixes
- Fix: propagate Runtime service→env; draw auto-injected addon edges on canvas ([d5a9d09](https://github.com/sislelabs/kuso/commit/d5a9d09b496637f2449840a5489f1c891620aaaa))
- Fix(release.sh): real breaking-change detection + hard-fail on tag-push collision ([84b21de](https://github.com/sislelabs/kuso/commit/84b21de934cdbe2acfb95a902f6d24e7053c6f06))

## [0.11.0] — 2026-05-15

### Other
- Fix+test(crons): reject Quartz ? + @-macros that kube CronJob can't parse (P1-6) ([964e52a](https://github.com/sislelabs/kuso/commit/964e52abaae28e35d80f8f9b793698a122dc6047))
- Ux(welcome): two real paths forward on non-admin GitHub-blocked state (UX P0-A) ([9a516d8](https://github.com/sislelabs/kuso/commit/9a516d8b5f2ecbe1be4408c0789973680cecf91a))
- Ux(services/new): deploy-from-image source mode (UX P0-B) ([a3dc105](https://github.com/sislelabs/kuso/commit/a3dc1051e3c433c372b6487b71d4ae957096cd36))
- Ux(deployments): surface build failure cause inline + banner (UX P0-C) ([dcf8c44](https://github.com/sislelabs/kuso/commit/dcf8c444f8dcfd92dbab3ed32a63c31b74283f99))

### ✨ Features
- Feat(cli): surface build error message in `kuso build list` ([c8ae68d](https://github.com/sislelabs/kuso/commit/c8ae68db87cf18e8eccd51d62b12967479ba00b8))

### 🐛 Bug Fixes
- Fix(crd): add spec.internal to kusoservices schema ([38f5dd1](https://github.com/sislelabs/kuso/commit/38f5dd10a7c187fcbab7a4ee278dee8eeffb5c04))
- Fix(sec): drop pods/portforward from kuso-server RBAC + document the split (Sec F-07 partial) ([89ff1ff](https://github.com/sislelabs/kuso/commit/89ff1ff825d3819151dafcf06b817d1819adb3fd))
- Fix(sec): validate static/buildpacks/image refs against shell injection (Sec F-03) ([01340ba](https://github.com/sislelabs/kuso/commit/01340bac56231230dc49ebafa1d09b7b36ec2e82))
- Fix(buildcontroller): stamp app.kubernetes.io/instance on build pods ([30e7294](https://github.com/sislelabs/kuso/commit/30e7294e2e5b751e01249c17f39e0029b99f6e34))
- Fix(sec): buildcontroller refuses unmanaged-namespace KusoBuild CRs (Sec F-02) ([67a67bb](https://github.com/sislelabs/kuso/commit/67a67bb572c9f4853332dfad45878ebd09bae180))
- Fix(buildcontroller,buildreaper): single-shot handler registration (Correct P0-3) ([fe4ea2e](https://github.com/sislelabs/kuso/commit/fe4ea2e0b04959dda47204275485bfc874a0c76f))
- Fix(kube): RMW retry on env/addon/cron updates closes lost-write on 409 (Correct P0-2) ([fe990ff](https://github.com/sislelabs/kuso/commit/fe990ff937dcb836ab9c7f076d74ba7cb6eb6ed4))
- Fix(install): restore managed-by label on the home namespace ([4cbe00d](https://github.com/sislelabs/kuso/commit/4cbe00d26b95d42a7c350478a48b6e6608451a46))
- Fix(rbac): grant kuso-server serviceaccounts:create for in-process buildcontroller ([20b5f58](https://github.com/sislelabs/kuso/commit/20b5f58d69e14929d650fc79fda46ca97346a128))
- Fix(install): chmod 0444 on admin password file so non-root kuso user can read ([74a8b9b](https://github.com/sislelabs/kuso/commit/74a8b9b577c0a5289651931356f83798b8d25789))

### 📝 Docs
- Docs: pass-4 review reports (post-v0.10.0) ([678452b](https://github.com/sislelabs/kuso/commit/678452b342849a3a6741a69da0537d44968543f4))

### 🔨 Refactors
- Refactor: drop more back-compat paths (HMAC auth, prisma-int64, env aliases) ([f74b59a](https://github.com/sislelabs/kuso/commit/f74b59aa3a4fc8f7fbfadc8916e5aaeacc6fef5f))
- Refactor: drop back-compat paths obsoleted by v0.10 + single-tenant policy ([5075b03](https://github.com/sislelabs/kuso/commit/5075b03c38eaeee64c797ccfb0a611969818f1ed))
- Refactor(db): introduce per-domain views over *DB (Arch P0-2 wedge) ([e8d4c7e](https://github.com/sislelabs/kuso/commit/e8d4c7e9f391f6ea25ed04a4d9fa081baa6c1777))
- Refactor(projects): extract service→env propagation to propagate.go (P0-1 partial) ([1b65756](https://github.com/sislelabs/kuso/commit/1b657567656733110a3b3a06cf0c90c19aa5fe30))
- Refactor(kube): owner-ref env + cron CRs to parent service (Arch P1-2) ([2974a35](https://github.com/sislelabs/kuso/commit/2974a35aff53d9f5f59e94dcc0eb57dc4fbfdb68))
- Refactor(kube): route list-by-labels through informer cache (Arch P1-1) ([73ae542](https://github.com/sislelabs/kuso/commit/73ae54217bf286515a7ca12a5fd8c8269ea5f4fe))
- Refactor(builds): extract pure helpers to refs.go (Arch P0-3 partial) ([ab7a53c](https://github.com/sislelabs/kuso/commit/ab7a53cd883db3cd5f555e3c01908cea3b7055e2))

### 🧪 Tests
- Test(buildcontroller): leader gate + running-map dedup + instance-label pin (P1) ([80c4e22](https://github.com/sislelabs/kuso/commit/80c4e222f178a201829c30b6b62a8644a6d1c2d9))
- Test(migration): cover import paths + extract interfaces (P1-5/P1-12) ([a909a26](https://github.com/sislelabs/kuso/commit/a909a26ef5b8d8534a7f238fe1757be972922d07))

## [0.10.0] — 2026-05-13

### Other
- Build(server): lay out workspace modules in Docker build context ([80567cc](https://github.com/sislelabs/kuso/commit/80567cc5d7d9a01383724445f86f4486449d7101))
- Build(server): bump go builder image to 1.26 (matches go.mod requirement) ([8ee5a98](https://github.com/sislelabs/kuso/commit/8ee5a983c711cd33c252c60b4e9036bb8b64c387))
- Ux(addon): dirty tracking + unified SaveBar in AddonOverlay (UX P0) ([b01f92b](https://github.com/sislelabs/kuso/commit/b01f92bbcfc14b5b0de74b872a7410a03fee93c8))
- Ux(project): honour ?tab= query param when opening overlay (UX P0) ([3bbd28f](https://github.com/sislelabs/kuso/commit/3bbd28f0d1e3c888e417b43788de568bee5b5492))
- Ux(P2 polish): SaveBar swallows promise rejections, /welcome handles non-admin GH (P2 batch) ([0d807ee](https://github.com/sislelabs/kuso/commit/0d807eed62cfa048ec00ee2a5ab99d10902cbdfe))
- Ux(overlay): scroll active tab into view on change, not every render (U-P1-I) ([2107563](https://github.com/sislelabs/kuso/commit/2107563e17d4f2995b3578a04e69c2118a75d599))
- Ux(overlay): surface saveError inline on the unified SaveBar (U-P1-H) ([ae6ac66](https://github.com/sislelabs/kuso/commit/ae6ac66aa4f0bb5f095bcb3e408dccea08658deb))
- Ux(service-logs): replace 'live tail' with honest 10s-poll copy (U-P1-G) ([ce5d3c4](https://github.com/sislelabs/kuso/commit/ce5d3c4921aa25c9908a89859c176c4a474d3d21))
- Ux(projects/new): wire restoreFormDraft for post-login restore (U-P1-F) ([fdc3f0d](https://github.com/sislelabs/kuso/commit/fdc3f0de6cceed4f716bf1787baaaa359b045c1d))
- Ux(logs): add scroll-pause indicator + jump-to-live affordance (U-P1-E) ([93e8266](https://github.com/sislelabs/kuso/commit/93e8266a32b9bdb67d1bde0a13d71554c6d215a2))
- Ux(welcome): rescue Step 2 dead end with explicit CTAs (U-P1-D) ([cb4201f](https://github.com/sislelabs/kuso/commit/cb4201f7c2292231487660e48bc4cdfd78c11f4f))
- A11y(projects): add health aria-label to project-card live counter (U-P1-C) ([a517a25](https://github.com/sislelabs/kuso/commit/a517a252a7e946e2a6376b5f99becac7a6e8089f))
- Ux(settings): show Activity tile for audit:read, not settings:admin (U-P1-B) ([bc605fa](https://github.com/sislelabs/kuso/commit/bc605fa0b91e4af678640e2e1a0781c900ea8b7c))
- Ux(variables): wire EnvVarsEditor save/discard into overlay SaveBar (U-P0-D) ([8325b52](https://github.com/sislelabs/kuso/commit/8325b52ef5a17cd26a8988cb99986fa97f869d29))
- Ux(projects): break /welcome redirect loop via sessionStorage memo (U-P0-C) ([318afc9](https://github.com/sislelabs/kuso/commit/318afc9651c88add1ad920419810a7b3ae3dd87b))
- Ux(welcome): add Step 3 deploy CTA, stop dumping users on empty canvas (U-P0-A) ([e3a8c20](https://github.com/sislelabs/kuso/commit/e3a8c20bcbe8729ca9b0358640e1cd43dee26f67))

### ✨ Features
- Feat(buildcontroller): render KusoBuild → Job in-process, retire helm path (D-01) ([be66c12](https://github.com/sislelabs/kuso/commit/be66c12fd45266479992edb007833b300cde0687))
- Feat(buildreaper): watch KusoBuild done-transitions, reap helm secrets (D-01 partial) ([0d102c1](https://github.com/sislelabs/kuso/commit/0d102c1ea3232e67a0afdcf1b4e1c7fa2e9cbbde))
- Feat(coolify-import): build commit endpoint + wizard commit step (U-P0-B) ([2f55270](https://github.com/sislelabs/kuso/commit/2f5527045f7392b197ddc641484bfbc44f3de17d))
- Feat(web): guided onboarding wizard at /welcome (U-P0-2) ([f8c71f1](https://github.com/sislelabs/kuso/commit/f8c71f19791c81af9972700b1c557337124d4132))
- Feat(import): Coolify import preview endpoint + wizard skeleton (U-P0-1) ([2bb386f](https://github.com/sislelabs/kuso/commit/2bb386feffdf23864887d191e2cd79e134540f1d))
- Feat(web): audit log UI under /settings/activity (U-P0-3) ([2b67f2f](https://github.com/sislelabs/kuso/commit/2b67f2fb6ed09539c2242f56c19c0e2e36b97469))

### 🐛 Bug Fixes
- Fix(coolify-import): conditional https:// prefix on GitRepository (Correct F-17) ([78b67fe](https://github.com/sislelabs/kuso/commit/78b67fefdfdf381a1a530c89f1b75afcec356eb2))
- Fix(projects): delta-ops retry on helm-operator conflict (Correct F-03) ([7b6cb4e](https://github.com/sislelabs/kuso/commit/7b6cb4ec697646fb22a863d133ae11c80771ac32))
- Fix(notify): wrap INSERT+cap-prune in one transaction (Correct F-01) ([8179a6d](https://github.com/sislelabs/kuso/commit/8179a6d6779b926e088b2f1bc8112053f6a1ef88))
- Fix(sec): NetworkPolicy gates BuildKit on kuso-managed namespace label (Sec P0-3) ([3cc6c57](https://github.com/sislelabs/kuso/commit/3cc6c57053ad5c3db2c24edd9d6964ea3a90af84))
- Fix(sec): honour X-Forwarded-* in invite URL only from trusted proxies (Sec P1-2) ([06d4909](https://github.com/sislelabs/kuso/commit/06d49098a7c4f2371894b2684329bb2df1e4e2d0))
- Fix(sec): validate repo.path against shell-injection (Sec P1-1) ([d7918f6](https://github.com/sislelabs/kuso/commit/d7918f65c63a42035fe6c2d17dd1338ad87d9862))
- Fix(sec): default KUSO_REQUIRE_SIGNATURES=true in install.sh (Sec P0-2) ([fab7cc8](https://github.com/sislelabs/kuso/commit/fab7cc8afa0d4b06529da5b4a89fa66f6320ad85))
- Fix(sec): gate POST /api/system/update on system:update perm (Sec P0-1) ([8491247](https://github.com/sislelabs/kuso/commit/849124701da5ba84f307f29d031b82a3268bc0e9))
- Fix(server): schema-drift surfaces via readyz, refuses writes (A-P0-3) ([3782c75](https://github.com/sislelabs/kuso/commit/3782c7585c47309ab9a1df647d65e243f12de0a9))
- Fix(security): generic Coolify error response (S-P2-1) ([e92493f](https://github.com/sislelabs/kuso/commit/e92493fff0ec6c4af557e0c1049da2090b8abb2c))
- Fix(security): label-selector concat sites → kube.LabelSelector (S-P1-3) ([445a6ec](https://github.com/sislelabs/kuso/commit/445a6ecfa94891edd55bc798fe25baaef42c7d8d))
- Fix(updater): honour requireSignatures on ErrUnsignedNoKey (S-P1-1) ([3d0cfb6](https://github.com/sislelabs/kuso/commit/3d0cfb66967cff2b365838023482112cacc2c4cd))
- Fix(security): SSRF guard on Coolify importer + shared httpx (S-P1-2) ([25dc58d](https://github.com/sislelabs/kuso/commit/25dc58da274413a2806cfdd7429e064a37965a8e))
- Fix(db): cap project IN-clause length in ListNotificationEventsForProjects (B8) ([7f14d2a](https://github.com/sislelabs/kuso/commit/7f14d2abe62503fff1dbc378008c28fccd064c19))
- Fix(handlers): pass ResponseWriter to MaxBytesReader (B7 from followup) ([8bb54ae](https://github.com/sislelabs/kuso/commit/8bb54ae9479613a0c085a79002848697136715b7))
- Fix(coolify): plumb ctx through client + cap response body (B4, B5) ([d7f3617](https://github.com/sislelabs/kuso/commit/d7f3617c2f580fffac87d7e55c67aad38786d754))
- Fix(projects): hoist KusoProject fetch out of per-env loop (B3 from followup) ([ce43778](https://github.com/sislelabs/kuso/commit/ce437786983eff348336d53de9b5d4014e2d6932))
- Fix(projects): hold per-service mutex in SetEnvWithOpts (B2 from followup) ([da0796a](https://github.com/sislelabs/kuso/commit/da0796a9976f2852147d432c06c9327a7c74c14e))
- Fix(backup): defer cancel() in cleanup path (B1 from followup review) ([f4dcf89](https://github.com/sislelabs/kuso/commit/f4dcf89cd4716fe1e635921dd6147e0c3c2c1280))
- Fix(build): bake env-detect image with rg+jq preinstalled (S-P2-3) ([763e4d9](https://github.com/sislelabs/kuso/commit/763e4d9a3f3bccffc17ec9f79a0e4d81fbfb3979))
- Fix(projects): single chokepoint for service→env propagation (A-P0-3) ([19d744b](https://github.com/sislelabs/kuso/commit/19d744b97a1634452ccbaead3192944fd30e9b6d))
- Fix(web): unified overlay SaveBar via useOverlayDirty (U-P1-1) ([fc8c3c2](https://github.com/sislelabs/kuso/commit/fc8c3c24a86649be8826501b1a71872032ad7fcd))
- Fix(web): CommandPalette indexes env vars + service actions (U-P2-8) ([3fc0310](https://github.com/sislelabs/kuso/commit/3fc0310e63fbe07e2e1cc0aa0181e976624f1517))
- Fix(web): EnvironmentSwitcher to Popover+Command primitive (U-P2-1) ([3142746](https://github.com/sislelabs/kuso/commit/3142746069badf0b9f75167935a2ab79983a79d7))
- Fix(web): kebab affordance on canvas nodes (U-P2-7) ([d086507](https://github.com/sislelabs/kuso/commit/d086507acd76620d19bdf04f58e0748b3eb2b03f))
- Fix(web): scope mobile interstitial to settings pages (U-P2-3) ([156002c](https://github.com/sislelabs/kuso/commit/156002c801a7ef137524a563080eebbdc2210c0a))
- Fix(web): split overlay drift chip into state pill + diagnostic (U-P2-9) ([fa8e559](https://github.com/sislelabs/kuso/commit/fa8e559213adc639580224b37530f1ac631012a0))
- Fix(web): explain "fresh addons" inline on non-prod banner (U-P2-2) ([ea734c3](https://github.com/sislelabs/kuso/commit/ea734c34c0a4d1205a3c7c94c845e9dcc4808fd9))
- Fix(web): pin Settings tab on service overlay (U-P1-2) ([f6909b0](https://github.com/sislelabs/kuso/commit/f6909b0ff5e65b7c71a35389405898b8ba29492b))
- Fix(notify): non-admin notifications bell with project-scoped feed (U-P1-4) ([36e754c](https://github.com/sislelabs/kuso/commit/36e754cf228191071c11b1eb874b4ef32f06cf1b))
- Fix(web): locked settings cards explain how to unlock (U-P1-7) ([e2f6012](https://github.com/sislelabs/kuso/commit/e2f60128e4e303a8e2356c2defafd7d9596b53d9))
- Fix(web): per-project Settings cog in TopNav (U-P1-8) ([64fbaa5](https://github.com/sislelabs/kuso/commit/64fbaa553c322757e0e2887a4c36b707ffe9bb10))
- Fix(web): hover-revealed service URL on project cards (U-P1-10) ([3f4bf80](https://github.com/sislelabs/kuso/commit/3f4bf801b3edf8a727114765c465606022d98209))
- Fix(web): partial-down + zero-live colors on project cards (U-P1-5) ([f9d8599](https://github.com/sislelabs/kuso/commit/f9d859972d16a12fba2df95fbb507a7fab0fb23e))
- Fix(web): Add addon CTA on empty project (U-P1-3) ([e10b490](https://github.com/sislelabs/kuso/commit/e10b490e736affdf3c0e1ef7108a7c85e2a60368))
- Fix(web): surface previews toggle on /projects/new (U-P1-6) ([7fd1de0](https://github.com/sislelabs/kuso/commit/7fd1de0dc2ea632a7d2e152f1f1868b763240380))
- Fix(web): description field on /projects/new (U-P2-4) ([5496f9d](https://github.com/sislelabs/kuso/commit/5496f9dd0cd59bd4a5b3b2305341b191d247b112))
- Fix(web): replace <service> placeholder in /projects/new URL preview (U-P2-5) ([b7de4a9](https://github.com/sislelabs/kuso/commit/b7de4a9684de41e515c2895e9daa5c1799bcf832))
- Fix(web): gate Updates settings card on SettingsAdmin (U-P2-6) ([d819163](https://github.com/sislelabs/kuso/commit/d8191630b581ac23c90ab508af0cefedae3f62bb))
- Fix(review): release signing, persistent rate limit, schema check + 5 more ([d15f720](https://github.com/sislelabs/kuso/commit/d15f720bdf4d45bef877b46460738ecb293ef794))
- Fix(review): architecture extracts + 8 more P1/P2 findings ([f3e852b](https://github.com/sislelabs/kuso/commit/f3e852b5bc6aa64f13b377ba9c96ee6ee7487c0b))
- Fix(review): land P0 review findings + 6 P1/P2 fixes ([6620e66](https://github.com/sislelabs/kuso/commit/6620e66451d85786f83ebceea69ff84ccb5be5ec))
- Fix(addon-sql): stop wide tables from blowing out the overlay ([9dacc6f](https://github.com/sislelabs/kuso/commit/9dacc6f5c3c016e6d7fd5a7ba3de8f683ab4066c))

### 📝 Docs
- Docs(auth): correct misleading fail-open comment on RevocationChecker (Sec P1-4) ([9f4fc8b](https://github.com/sislelabs/kuso/commit/9f4fc8b9994c87a9076ba3f064d8ab0f87be624d))
- Docs: pass-3 review reports ([780d9e4](https://github.com/sislelabs/kuso/commit/780d9e45546a487196b5c2514acb7536323160f7))
- Docs: schema-migration recipe + release.sh nudge (A-P1-5) ([d30554c](https://github.com/sislelabs/kuso/commit/d30554ca59141d2451072c8416c95254a3f6b0b6))
- Docs: P2 security polish — env-detect tag note + ListInstallations scope (P2 batch) ([8862b09](https://github.com/sislelabs/kuso/commit/8862b09b52f5e8500c9cca7f4ff8cef5e05b40d9))

### 🔨 Refactors
- Refactor(api): fill out apiv1 with service + addon + env DTOs (A-01) ([b09ff98](https://github.com/sislelabs/kuso/commit/b09ff987b3fdcffd5eec6d2756874abd4e825b33))
- Refactor(import): extract internal/migration service from handler (B-01) ([11bbdde](https://github.com/sislelabs/kuso/commit/11bbddeca744319896512d816d83f51299f4cc99))
- Refactor(coolify): promote mapping helpers to shared module (A-04) ([e097cd6](https://github.com/sislelabs/kuso/commit/e097cd6223ab9cbf2a414e8ddb5a32cdcdb5cce6))
- Refactor(architecture P2): rename nodes→nodeshape, sweep stale propagator refs (P2 batch) ([ad49e33](https://github.com/sislelabs/kuso/commit/ad49e330486a25c52dca163f3fb4601182679d31))
- Refactor(server): handlers decode POST/PATCH projects via apiv1 (A-P1-4) ([1c3c526](https://github.com/sislelabs/kuso/commit/1c3c526614eed587d94387839dad5a06c44ff8f0))
- Refactor(coolify): extract to shared workspace module (A-P0-1 from followup) ([4e710e5](https://github.com/sislelabs/kuso/commit/4e710e5204d3d96d08e1454d24d82722eb8b0c96))
- Refactor(projects): delete unused facades.go (A-P1-3 from followup) ([9423b54](https://github.com/sislelabs/kuso/commit/9423b5419f8c72c14f646ab3e3881bf22f023775))
- Refactor(projects): delete invalidateDescribe shim (A-P1-2 from followup) ([a00e3c2](https://github.com/sislelabs/kuso/commit/a00e3c28daf0ac2730e85a58a7becd2b5eda3793))
- Refactor(projects): delete dead per-field propagators (B6 from followup) ([a3aab80](https://github.com/sislelabs/kuso/commit/a3aab80b4c898af8db49ab06d0ab2a3f518d0690))
- Refactor(projects): introduce ProjectAPI / ServiceAPI / EnvironmentAPI facades (A-P1-1) ([eb50117](https://github.com/sislelabs/kuso/commit/eb50117e46a86070d0a59fe788be52d2c9e4efd5))
- Refactor(api): extract shared apiv1 DTO module (A-P1-3) ([472c2cd](https://github.com/sislelabs/kuso/commit/472c2cd2f09ca88cf98802e70cb9729bbcc4ac44))
- Refactor(http): extract mountAuthenticatedRoutes out of NewRouter (A-P1-2) ([d6b25cc](https://github.com/sislelabs/kuso/commit/d6b25cc79420a81ab53dbc09503d43b6f2212dba))
- Refactor(web): move shared-secrets API calls into features/ (A-P1-8) ([05737ce](https://github.com/sislelabs/kuso/commit/05737ce7cb9cfbef74c32bea1ea579a2220c9e7a))

## [0.9.79] — 2026-05-11

### Other
- Ux(service-settings): drop "test access" button + style Internal-only as toggle ([20679e3](https://github.com/sislelabs/kuso/commit/20679e3ef2ab0a374bca3443e76d44cd108f1681))

## [0.9.78] — 2026-05-11

### ✨ Features
- Feat: security hardening + project export/import + CLI parity ([dd2bb08](https://github.com/sislelabs/kuso/commit/dd2bb0860a04774e009b92f323d4a1fc82896d1f))

### 🐛 Bug Fixes
- Fix(updater): graceful default for unsigned-no-key state ([b5d54cc](https://github.com/sislelabs/kuso/commit/b5d54cc38bc58d5350e7bc1e2ae774eb615591b0))

## [0.9.77] — 2026-05-11

### Other
- Ux: trim user dropdown + alpha-sort env vars ([872c825](https://github.com/sislelabs/kuso/commit/872c8254f390c9c9fb0e253c7d7f58e5553acd3e))

## [0.9.76] — 2026-05-11

### Other
- Ux(settings): tighter Source + Build rows ([3301a20](https://github.com/sislelabs/kuso/commit/3301a2076b348f8244aedaf4d3a5c2e1446ae3cf))

## [0.9.75] — 2026-05-11

### ✨ Features
- Feat(github): one-click "Sign in with GitHub" provisioning for services ([d13cb5b](https://github.com/sislelabs/kuso/commit/d13cb5b8b7a75da3bf68991c1e81b2600c5f6812))

### 🐛 Bug Fixes
- Fix(builds): poll every 5s, not 30s — BuildKit warm-cache builds completed in <30s so the poller's first tick saw 'succeeded' without ever observing 'running'. UI showed PENDING all the way through despite logs streaming. ([de32a74](https://github.com/sislelabs/kuso/commit/de32a74418ff29d5b91436f55ede8ff1b569dd83))

## [0.9.74] — 2026-05-11

### Other
- Ux(canvas): pulse on pending/queued builds too, not just running ([db5dc7a](https://github.com/sislelabs/kuso/commit/db5dc7a85b94fb0e64bbc076f121d8f9b458d03a))

## [0.9.73] — 2026-05-11

### Other
- Build: long-lived shared BuildKit daemon — Coolify-style architecture ([a060ef7](https://github.com/sislelabs/kuso/commit/a060ef7f005a6dd002d1748d728f330dd5076e30))
- Build: swap kaniko for moby/buildkit:rootless ([fdc8f70](https://github.com/sislelabs/kuso/commit/fdc8f70a13e09a21b257c9fd5a8e9ba76c6c0878))

### 🐛 Bug Fixes
- Fix(kusobuild): buildkit cache ref must be tag-based (repo:buildcache) — kaniko used a /<repo>/.cache path suffix which buildkit's registry exporter rejects as 'invalid reference format' ([0726a4c](https://github.com/sislelabs/kuso/commit/0726a4caf424ce41a1c94eda0f2e761d336a5884))
- Fix(kusobuild): hardcode buildkitd host — values.yaml didn't define .buildkitd subtree and helm fails on nil-pointer access in templates. The service name is invariant across kuso installs anyway. ([505f24c](https://github.com/sislelabs/kuso/commit/505f24c62e1179900967fed6e0cbf6553f4f6ce4))
- Fix(buildkitd): readiness probe must use --addr tcp:// — buildctl defaults to unix socket which doesn't exist when daemon is TCP-only ([3e6668a](https://github.com/sislelabs/kuso/commit/3e6668ad11a9cdd8917942294478b27975f62c6c))
- Fix(kusobuild/buildkit): allowPrivilegeEscalation=true + SETFCAP/SETPCAP — rootlesskit's newuidmap is setuid, needs both to install the inner-userns UID map. Without these buildkitd never starts ('newuidmap: Could not set caps'). ([a3ca62a](https://github.com/sislelabs/kuso/commit/a3ca62a282eb38e9835cbb761b446727ad51ca07))
- Fix(kusoenvironment): drop pod-level runAsNonRoot — rejects any image with a named USER (nextjs, node, nginx, etc.). Container-level cap drops kept; that's the real blast-radius reduction. ([318fd76](https://github.com/sislelabs/kuso/commit/318fd76b18f4e87e10e59f7f9678e7a7cc61111f))
- Fix(kaniko): grant CHOWN/DAC_OVERRIDE/FOWNER/SETUID/SETGID — drop ALL killed every build at base-image rootfs unpack ('chown /etc/gshadow: operation not permitted'). allowPrivilegeEscalation:false kept so no setuid escape; kaniko's own user-ns sandbox contains the rest. ([7dc8b50](https://github.com/sislelabs/kuso/commit/7dc8b50b69188c7041e341a8392f238d73d2e9ed))
- Fix(kusobuild): pod-level fsGroup only, no runAsUser cascade — env-detect needs root to apk add ripgrep/jq, cache-init needs UID 1000, kaniko needs root. Previous pod-level runAsUser:1000 broke env-detect (exit 99 from apk add EACCES on /etc/apk). ([81faffb](https://github.com/sislelabs/kuso/commit/81faffbefa1033a6a135dc32f71771897a1ff400))
- Fix(kusobuild): drop the root-only chmod in cache-init; fsGroup already grants write on the dirs we mkdir. Non-owner chmod against the PVC mount point exited non-zero and killed every build. ([98f515e](https://github.com/sislelabs/kuso/commit/98f515e9fe586cefc2ed07be1c9569ed7bc15d7b))
- Fix(kusobuild): pod-level fsGroup+UID so cache PVC mounts writable by cache-init (UID 1000). Previous runs created the PVC under root via kaniko's UID 0, and the next run as UID 1000 couldn't mkdir under /cache. ([0b7f5b8](https://github.com/sislelabs/kuso/commit/0b7f5b804582ea6f4b50af7622a4c87b0d2f8ccc))
- Fix(s3 addon): pin HOME=/tmp + emptyDir for mc client config — running as non-root UID 1001 defaulted HOME to /, mkdir /.mc EACCES. ([07496b8](https://github.com/sislelabs/kuso/commit/07496b889775c1ec1dbf910d682e1809250ba454))
- Fix(addons): pod-security UID/GID for each addon kind so runAsNonRoot ([335ac24](https://github.com/sislelabs/kuso/commit/335ac24ccdde523e55c2257c0b7767db4474f902))
- Fix(operator): drop legacy Kind=Kuso watch — entire reconcile loop ([853a43f](https://github.com/sislelabs/kuso/commit/853a43f8788f7aba6f87ba5bb13015d4bfcb7966))
- Fix(deploy): pin operator to v0.9.59 + bump memory limit to 512Mi ([01f5470](https://github.com/sislelabs/kuso/commit/01f54706b9acc29cc7cbc90f02c0c338dd291784))
- Fix(install.sh): pin operator default to v0.9.59 (last actually-built tag); v0.9.60 release.sh decided 'operator unchanged' and pinned release.json to .59. The default here was stale and caused a fresh install to ImagePullBackOff on the operator deployment. ([454a591](https://github.com/sislelabs/kuso/commit/454a591eaeb787935c74269cce9dd395e1ec8dbb))
- Fix(postgres-dsn-stamp): add RBAC for services + drop dead -app rule ([49e8544](https://github.com/sislelabs/kuso/commit/49e854479e566f0adf4fde34b09ae0713ccb1885))
- Fix(postgres-dsn-stamp): read from kuso-postgres-conn, not -app ([857c167](https://github.com/sislelabs/kuso/commit/857c167eb7ff486e7273036a7b0a109f740961a9))
- Fix(deploy): use alpine/k8s:1.30.4 not rancher/kubectl:v1.30.4 ([485c08b](https://github.com/sislelabs/kuso/commit/485c08b3508c63eb1b157623a1f44c6a35d6ff86))
- Fix(deploy): replace bitnami/kubectl:1.30 (deprecated, pulled from ([5040a67](https://github.com/sislelabs/kuso/commit/5040a6758a6ee7efb44e2f4f10bd684b92ec0d0b))
- Fix(logs): build pod logs work via REST tail + add --build CLI flag ([eaaaae8](https://github.com/sislelabs/kuso/commit/eaaaae8931395ec72885f9e138d9f26e5ea82847))

## [0.9.60] — 2026-05-10

### 🐛 Bug Fixes
- Fix: apply scoped to project + CLI image-runtime + skill accuracy ([8e7d418](https://github.com/sislelabs/kuso/commit/8e7d4185a820bca287ccf9e5d9b7cf2c720448a9))

## [0.9.59] — 2026-05-10

### Other
- Skill: drop-in kuso skill for Claude Code ([4735c52](https://github.com/sislelabs/kuso/commit/4735c52517b8137c7da4fe1332d7317183a243e1))
- Hardening pass: pod-security, RBAC, CSRF, multi-ns logs, mobile incident ([bb1386f](https://github.com/sislelabs/kuso/commit/bb1386fe1a4354faa6ab2e52043fbe1a478b602b))

### 📝 Docs
- Docs: surface "set your app's URL env var" hint on custom-domains ([90c6d5f](https://github.com/sislelabs/kuso/commit/90c6d5f1903c6ec94ecb91c70a844ad5245ce038))

## [0.9.58] — 2026-05-08

### 🐛 Bug Fixes
- Fix two regressions ([595caec](https://github.com/sislelabs/kuso/commit/595caecc71611a722c68453dcb165274fbed57fb))

## [0.9.57] — 2026-05-08

### Other
- Build: lighter kaniko + capture OOMKilled in failure reason ([fc6e587](https://github.com/sislelabs/kuso/commit/fc6e58729bb177a69607b86102d845c9dc0c42a0))

## [0.9.56] — 2026-05-08

### Other
- Ux: drop redeploy split-button + widen settings rows ([71559a8](https://github.com/sislelabs/kuso/commit/71559a881db905e1ab78430d301d21e48521df18))

## [0.9.55] — 2026-05-08

### Other
- Gh: smarter, more resilient build-trigger flow ([a366108](https://github.com/sislelabs/kuso/commit/a3661088d909cbc897035c7a4bd2add19ee4e2be))

## [0.9.54] — 2026-05-08

### Other
- Ux: deep review pass — 20 fixes across surface ([6ba8cbf](https://github.com/sislelabs/kuso/commit/6ba8cbf19094732e5bebf9de2eab2dd1d2dc0016))

## [0.9.53] — 2026-05-08

### 👷 CI
- Ci: register react-hooks plugin + fix 22 lint errors ([e403395](https://github.com/sislelabs/kuso/commit/e40339555eb80d6b8039ece743d4c44fa12f2352))

## [0.9.52] — 2026-05-08

### 🐛 Bug Fixes
- Fix(env-switcher): always set ?env=<name>, even for production ([b855bdd](https://github.com/sislelabs/kuso/commit/b855bdd34e8d19bc78ef982edf6f0574cfc33f65))

## [0.9.51] — 2026-05-08

### 🐛 Bug Fixes
- Fix(env-switcher): rows are real <a href> links ([4709b67](https://github.com/sislelabs/kuso/commit/4709b674578446891b986cf4f39705ebac673e8c))

## [0.9.50] — 2026-05-08

### 🐛 Bug Fixes
- Fix(env-switcher): roll-our-own dropdown, both directions work ([a0a8df3](https://github.com/sislelabs/kuso/commit/a0a8df35e52ac54e12a948a61c535814be5c742f))

## [0.9.49] — 2026-05-08

### 🐛 Bug Fixes
- Fix(ui): drop discard-changes prompt + plain-button env switcher ([c4246e9](https://github.com/sislelabs/kuso/commit/c4246e967ee783e3040aea2ae26be11b6eaea79f))

## [0.9.48] — 2026-05-08

### 🐛 Bug Fixes
- Fix(envs): clone service envVars too; switcher click; pulse on running build ([0701d84](https://github.com/sislelabs/kuso/commit/0701d84e45538a492d7662ee40a9c73d4b13160a))

## [0.9.47] — 2026-05-08

### 🐛 Bug Fixes
- Fix(envs): cloned env CR uses -production suffix, not bare service name ([410161e](https://github.com/sislelabs/kuso/commit/410161e32c5f4605f7fbc52363706982755e1f38))

## [0.9.46] — 2026-05-07

### 🐛 Bug Fixes
- Fix(envs): clone sibling URLs + image, dedupe env CR name + host ([7568864](https://github.com/sislelabs/kuso/commit/7568864ad6cfb976d312b95065c7d2d4d7e8363a))

## [0.9.45] — 2026-05-07

### ✨ Features
- Feat(envs): non-prod banner + per-env branch input + previews copy ([c0d9912](https://github.com/sislelabs/kuso/commit/c0d9912ab820f239322a583a9f3402e33bbce229))

## [0.9.43] — 2026-05-07

### ✨ Features
- Feat(envs): project-level environment groups with addon mirroring ([efafe68](https://github.com/sislelabs/kuso/commit/efafe6839ca8c40a21a2fe9b3ad1946dd579c4e5))
- Feat(settings/github): rich App status with installations + repo coverage ([7aaa5b3](https://github.com/sislelabs/kuso/commit/7aaa5b39c7b43822d16157600ebe3e55aa355bb9))

## [0.9.42] — 2026-05-07

### 🐛 Bug Fixes
- Fix(canvas): status border honors prod pod, not pending/queued builds ([3d4f34c](https://github.com/sislelabs/kuso/commit/3d4f34c372686bae84d582c4ed5d646a20b6be14))

## [0.9.41] — 2026-05-07

### 🐛 Bug Fixes
- Fix(deep-review-5): close 22 scalability + UX findings from second deep review ([ad7ffff](https://github.com/sislelabs/kuso/commit/ad7ffffe25c327d94f872ed0f7a01b7cd15b3d33))

## [0.9.40] — 2026-05-07

### ✨ Features
- Feat(notifications): clear-all button in the bell dropdown ([8208913](https://github.com/sislelabs/kuso/commit/820891342fdc92b595f015f6c31b34cbc83a7532))

### 🐛 Bug Fixes
- Fix(metrics-scrape): rotate kuso-server too; clamp Prometheus secret mount ([762184d](https://github.com/sislelabs/kuso/commit/762184d9cfbc4d5595e2243f70122d706e1f6cd9))
- Fix(deep-review-4): close trailing items from the deep-review batch ([28c1ea5](https://github.com/sislelabs/kuso/commit/28c1ea5d5d344a65fc92d02e7632c58172941ada))
- Fix(deep-review-3): close audit findings from post-batch review ([ebb4b0d](https://github.com/sislelabs/kuso/commit/ebb4b0d920b79d21375e935357c84ed8878600fd))
- Fix(deep-review-2): CNPG default, real backup/restore, token invalidation, settings UX ([4a6a5ef](https://github.com/sislelabs/kuso/commit/4a6a5efc2c97f785f0d0988a10c194bfeea6cf82))
- Fix(deep-review): close ~30 audit findings across data, kube, security, UX ([b92cd20](https://github.com/sislelabs/kuso/commit/b92cd207fa81cd9402be554e50c3a16403b1df7f))
- Fix(addons): unbreak helm parse — \${{ }} in comments tripped Go templates ([e45eb61](https://github.com/sislelabs/kuso/commit/e45eb61a48bf176d826a47f67595f5991c9e904f))

### 🧪 Tests
- Test(kube): refresh CRD golden snapshots for v0.9.39 ([7098b46](https://github.com/sislelabs/kuso/commit/7098b467639a2356091f2e92dcc2289817fdb244))

## [0.9.39] — 2026-05-07

### ✨ Features
- Feat(addons): ship Mailpit + NATS + MeiliSearch + ClickHouse ([a040e58](https://github.com/sislelabs/kuso/commit/a040e584fefd452208e8a3018472200384d0542b))

## [0.9.37] — 2026-05-07

### ✨ Features
- Feat(ha): kuso-server runs on worker nodes via kuso-k3s-token Secret ([2f793a6](https://github.com/sislelabs/kuso/commit/2f793a68e7262b98fa777002da59a04bc37fbec4))

### 📝 Docs
- Docs: reposition kuso as multi-node, Postgres-backed, HA-capable ([6a8a44b](https://github.com/sislelabs/kuso/commit/6a8a44b4ad2a2e0205a34fb13e2470fa39f61de1))

## [0.9.36] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): chart-level no-op gate stops resurrection of done builds ([255961a](https://github.com/sislelabs/kuso/commit/255961a5be6636058d3da56fdb0e9335386b5de2))

## [0.9.35] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs): copy-friendly build logs ([94534ed](https://github.com/sislelabs/kuso/commit/94534ed3372d0d62d6ac6d6f56981c33b5242caf))

## [0.9.34] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): tighten pending→running chip latency ([6f6c4f8](https://github.com/sislelabs/kuso/commit/6f6c4f80f4d20969510d2af7af32e5e9c77e50f3))

## [0.9.33] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): GitHub installation falls back to service-level ([29f841b](https://github.com/sislelabs/kuso/commit/29f841bdf508ce5bfd8041c336c3ab713f4350ec))

## [0.9.32] — 2026-05-07

### 🐛 Bug Fixes
- Fix(env-dialog): branch field references the picked service's repo ([a3e8653](https://github.com/sislelabs/kuso/commit/a3e865335c9c8fec76671f4f993b18a0cf874e57))

## [0.9.31] — 2026-05-07

### 🐛 Bug Fixes
- Fix(settings/builds): preset cards show real headroom math ([70581ac](https://github.com/sislelabs/kuso/commit/70581ac275066fb452c64b51724977deef496823))

## [0.9.30] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): queue at cap-hit instead of returning 409 ([148c9f8](https://github.com/sislelabs/kuso/commit/148c9f8dc7cd36f4062b493de87edc978c39a3f3))

## [0.9.29] — 2026-05-07

### 🐛 Bug Fixes
- Fix(builds): orphaned cancelled-build pods don't block the cap ([c491067](https://github.com/sislelabs/kuso/commit/c49106721b9ee2a3f5dd2192ea26a7e82efb3e8e))

## [0.9.28] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs): swallow transient "container is waiting" lines while build pod boots ([399cbab](https://github.com/sislelabs/kuso/commit/399cbab48ca089303ac8d508c98f3f06078df944))

## [0.9.27] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): flag rolloutPending during helm-operator reconcile lag ([7502832](https://github.com/sislelabs/kuso/commit/750283243eed46414c6c971e10ff015af12ffdc9))

## [0.9.26] — 2026-05-07

### ✨ Features
- Feat(chart): zero-downtime env rollouts with readinessProbe + maxSurge=1 ([81f9b4b](https://github.com/sislelabs/kuso/commit/81f9b4b4b3c007a87c7eb533ae52231b8ed27cdc))

### 🐛 Bug Fixes
- Fix(drift-banner): rolling-out beats out-of-date; honest copy ([b5a5f3d](https://github.com/sislelabs/kuso/commit/b5a5f3de5d164889f01012f1ccb49008b2d3e505))

## [0.9.25] — 2026-05-07

### 🐛 Bug Fixes
- Fix(env-editor): banner only fires from local save, never from server-side lastRolloutAt ([0133194](https://github.com/sislelabs/kuso/commit/01331940150b25bb054d8ff1edc1dc052427bae4))

## [0.9.24] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): only emit lastRolloutAt when there's a recent actual edit ([550716e](https://github.com/sislelabs/kuso/commit/550716ee94579ad5ac8728ee0ee510883fbfda60))

## [0.9.23] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): banner survives refresh + ACTIVE chip flips on build success ([2085aaf](https://github.com/sislelabs/kuso/commit/2085aaf0872d0ca0c49c4654f9826d3d5e3ae3aa))

## [0.9.22] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): pod-creation-time vs last-spec-edit makes badge survive refresh ([c396670](https://github.com/sislelabs/kuso/commit/c396670fc28b70de77cf3926e69c62058e5ab8f5))

## [0.9.21] — 2026-05-07

### 🐛 Bug Fixes
- Fix(env-editor): sticky 60s banner after save so users see rollout signal ([fd4cee8](https://github.com/sislelabs/kuso/commit/fd4cee8ad2a3101482ca6952531f149e73e3729f))

## [0.9.20] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): compare env CR spec against running pod, not deployment template ([6382433](https://github.com/sislelabs/kuso/commit/63824330a237909e93a715606a98cfae2f267c33))

## [0.9.19] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): derive RolloutPending from Deployment, not env-CR observedGeneration ([185f1d1](https://github.com/sislelabs/kuso/commit/185f1d1f60c3bf724bc2b70ade1baaa86bdfcba4))

## [0.9.18] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs/builds): cancel survives operator restart, friendlier pod-not-found ([d5c741c](https://github.com/sislelabs/kuso/commit/d5c741c76fa412e221ba73f4c0d83e8dcf152896))

## [0.9.17] — 2026-05-07

### 🐛 Bug Fixes
- Fix(http): make statusRecorder a Hijacker so WS upgrades work ([d0cd35f](https://github.com/sislelabs/kuso/commit/d0cd35f2c039cd01409595651ed095bf5181ed47))

## [0.9.16] — 2026-05-07

### 🐛 Bug Fixes
- Fix(logs): clean WS close + suppress reconnect after end-of-stream ([398b44b](https://github.com/sislelabs/kuso/commit/398b44b87dd2090acfa8cddebd4859da6ededf51))

## [0.9.14] — 2026-05-07

### 🐛 Bug Fixes
- Fix(drift): correct env label key (env, not env-kind) ([acf0552](https://github.com/sislelabs/kuso/commit/acf0552a54ff9b11122c8f8c399c6ebb5fdb125f))

## [0.9.13] — 2026-05-07

### 🐛 Bug Fixes
- Fix: tab padding, settings-row hint overlap, drift label-selector miss ([43c5846](https://github.com/sislelabs/kuso/commit/43c5846b860783eb028da3ebba7096254d7d8163))

## [0.9.12] — 2026-05-07

### 🐛 Bug Fixes
- Fix: env editor focus loss, build-log "connection lost", drift invalidate-on-save ([99ec110](https://github.com/sislelabs/kuso/commit/99ec11004616e9fe1b9e8066a54567f566f0e834))

## [0.9.11] — 2026-05-07

### ✨ Features
- Feat(drift): compare env CR ↔ live deployment, surface "out of date" ([563800a](https://github.com/sislelabs/kuso/commit/563800a81adef89eae73f2c7748ebe479ba10dff))

### 🐛 Bug Fixes
- Fix(kusoproject): quota.enabled default → false ([e8cf2e2](https://github.com/sislelabs/kuso/commit/e8cf2e2e23fe1fd07dbec469818665319c9a25bf))

## [0.9.10] — 2026-05-07

### 🐛 Bug Fixes
- Fix: NetworkPolicy podSelector cluster wipe + audit follow-ups ([108a5a5](https://github.com/sislelabs/kuso/commit/108a5a50e4f4b5b374bd351544ea8aa9a44210b6))

## [0.9.9] — 2026-05-06

### ✨ Features
- Feat: parallel-run sweep — leader election, ha addon, node bootstrap, metrics, network policies ([c6921b9](https://github.com/sislelabs/kuso/commit/c6921b97c37d6ac6d34045a845e0b8aa1508ab06))

### 🐛 Bug Fixes
- Fix: T1-E + T2-A + T2-C + T2-D + T2-F + T2-H + T2-K + T2-J + S-8 + log search bug + perf hardening ([f323140](https://github.com/sislelabs/kuso/commit/f323140b970b116b7fac5dcd753bae95e3cef08f))
- Fix: triage T1 (concurrent builds, RBAC gap, project cascade, addon retain) + perf hardening ([de74a24](https://github.com/sislelabs/kuso/commit/de74a24281d89e67d43e9513528f20f6471a34cd))
- Fix: NotificationsButton conditional-hook bug + stale audit comment ([4dc1de2](https://github.com/sislelabs/kuso/commit/4dc1de2337435fd714195a51fb74a6e1d52db38e))
- Fix(security): rework after audit re-review ([4b997a2](https://github.com/sislelabs/kuso/commit/4b997a233aef90c90648efe2e02c42873888c8d2))
- Fix(security): triage audit's P0 + P1 findings ([e41723b](https://github.com/sislelabs/kuso/commit/e41723bf2312c6ed6520d6b727d698b5778afb69))
- Fix(env): per-var edits now propagate to env CR + drift indicator ([dbe23ff](https://github.com/sislelabs/kuso/commit/dbe23ffc902df023c3a46c5a9c439e10666a4610))
- Fix(security): P0-1 BackupsHandler — gate all six methods ([bf0d72a](https://github.com/sislelabs/kuso/commit/bf0d72a5bf28b893d1e6d725d3a91b8c2bc20027))
- Fix(security): plug audit P0s — auth gates, redirect, signing, broken delete ([bc35380](https://github.com/sislelabs/kuso/commit/bc353808ff2f5f8a9247e40acc8bb860d2224af0))

## [0.9.8] — 2026-05-06

### ✨ Features
- Feat(env): auto-detect missing env vars at build + crash time ([169a845](https://github.com/sislelabs/kuso/commit/169a845b0a5b52a4e9fca27cc7645e364ef7910c))

## [0.9.7] — 2026-05-06

### 🐛 Bug Fixes
- Fix(domains): use Mozilla public-suffix list for FQDN check + skip stable nixpacks ship ([3655e78](https://github.com/sislelabs/kuso/commit/3655e780ffbaeddfee47286f67ffd8b5288f208c))

## [0.9.6] — 2026-05-06

### 🐛 Bug Fixes
- Fix(domains): reject non-public FQDNs at edit + filter from ingress TLS ([f6fbe68](https://github.com/sislelabs/kuso/commit/f6fbe6854d15d47f5af2714b1a33af5f8b92049b))

## [0.9.5] — 2026-05-06

### 🐛 Bug Fixes
- Fix(networking): auto-inject PORT, propagate baseDomain, audit cleanup ([552076b](https://github.com/sislelabs/kuso/commit/552076bb35e19089fb0d234b5f3617189619d33f))

## [0.9.4] — 2026-05-06

### 🐛 Bug Fixes
- Fix(projects): live-services count was inflated by desired>0 ([a901500](https://github.com/sislelabs/kuso/commit/a9015008be1c591d09ae94de1d5f4e241d2db682))

## [0.9.2] — 2026-05-06

### ✨ Features
- Feat(settings): admin-tunable build resources + concurrency cap ([39d1456](https://github.com/sislelabs/kuso/commit/39d14566387df43336d7b002fb9c99c45d1d9dbf))

### 🐛 Bug Fixes
- Fix(builds): bump kaniko memory limit 1Gi → 2Gi for nixpacks snapshots ([0257cc1](https://github.com/sislelabs/kuso/commit/0257cc1b4983eab8f9a240cd2101cc5c3ab8f6df))

## [0.9.1] — 2026-05-05

### 🐛 Bug Fixes
- Fix(install): kusocrons CRD + eager PriorityClass + pod-create race ([7f82f73](https://github.com/sislelabs/kuso/commit/7f82f7308fcaa9d226ac418563475fe21a61ab68))
- Fix(install): drop Secret block from postgres.yaml ([6abc8ea](https://github.com/sislelabs/kuso/commit/6abc8eae60c3e2d06c9d4e55a2b010bd051223fc))

## [0.9.0] — 2026-05-05

### Other
- Release sign + build node pool + CRD schema golden + parity check ([c129fbe](https://github.com/sislelabs/kuso/commit/c129fbe183de005ccaf94b17583d489f4ed0dff2))
- Hygiene: R4 R5 S6 S7 S10 from the v0.8.13 audit ([5c62204](https://github.com/sislelabs/kuso/commit/5c62204f72ffe9766e008607b47cb0cb19a30b6f))
- Deploy: postgres StatefulSet + RollingUpdate for kuso-server ([06b25a4](https://github.com/sislelabs/kuso/commit/06b25a411c443d1c85bbda77b547a81dfc480f31))
- Db: switch from SQLite to Postgres ([b391e0b](https://github.com/sislelabs/kuso/commit/b391e0bb74a2d52ebf90e5e590864993fe6b777b))

### ✨ Features
- Feat(web): Errors tab on the service overlay ([66b7848](https://github.com/sislelabs/kuso/commit/66b78480da89800d8f22cd2d6970391fad870ccd))
- Feat: Sentry-style error feed for deployed services ([82d51bb](https://github.com/sislelabs/kuso/commit/82d51bbb268071bd6892c0a9a6f78296bb598e4b))

## [0.8.13] — 2026-05-05

### Other
- Hardening(security+resilience): authz, ssrf, cancel-respawn, sig-prep ([13703c1](https://github.com/sislelabs/kuso/commit/13703c16710517e88a1dfa02b7d1a0bb77ffccf4))

## [0.8.12] — 2026-05-05

### 🐛 Bug Fixes
- Fix(builds): admission counts legacy-labelled pods + cap kaniko at 1Gi ([a0de3d7](https://github.com/sislelabs/kuso/commit/a0de3d7cf1f3cde04b684da1840aa72ac3631ea2))

## [0.8.11] — 2026-05-05

### 🐛 Bug Fixes
- Fix(canvas): age badge shows latest-build age, not env-CR age ([ff5e07f](https://github.com/sislelabs/kuso/commit/ff5e07fa18c71cc15821f1ab00dbf104543d8cd2))

## [0.8.10] — 2026-05-05

### Other
- Resilience(builds+platform): cluster-truth admission + auto-harden ([e349d73](https://github.com/sislelabs/kuso/commit/e349d73d6b0a2241184914c36eab3231afccb6bd))

## [0.8.9] — 2026-05-05

### Other
- Hardening(builds): close TOCTOU, deflake retention, drop spoof surface ([b9df890](https://github.com/sislelabs/kuso/commit/b9df890f9e5982297cd5874bd0b2288d3cb732fb))

### ⚡ Performance
- Perf(builds): persistent /nix store + lang dep cache + baked nixpacks image ([1197d84](https://github.com/sislelabs/kuso/commit/1197d8453d4e2f3e49a8e1ab468440839e64fb71))

## [0.8.8] — 2026-05-05

### 🐛 Bug Fixes
- Fix(builds): gate queued-build kaniko Job on spec.image, not operator ([ca898b7](https://github.com/sislelabs/kuso/commit/ca898b70c30c9c72b24e264bc8db3bdc27bfff93))

## [0.8.7] — 2026-05-05

### ✨ Features
- Feat(builds): real queue + trigger context + pod-phase log frames ([b045a73](https://github.com/sislelabs/kuso/commit/b045a737e0fbc1000da1d214eb06c8a65b3905ed))

## [0.8.6] — 2026-05-05

### ✨ Features
- Feat(builds): coolify-style deployment lifecycle (cancel, dur, log archive) ([7f7a07c](https://github.com/sislelabs/kuso/commit/7f7a07c7073875b1e604ea843b37a04dcde35cd2))

## [0.8.5] — 2026-05-05

### 🐛 Bug Fixes
- Fix(cleanup): skip pods+jobs owned by KusoBuild CRDs ([e05c772](https://github.com/sislelabs/kuso/commit/e05c772da114835242c237494cb3624cc7b6d664))

## [0.8.4] — 2026-05-05

### ✨ Features
- Feat: kuso-server resilience pack + cluster cleanup endpoint ([1a3333f](https://github.com/sislelabs/kuso/commit/1a3333f16b2a72724a8bdfdbfe6bfab638a0b18a))

## [0.8.3] — 2026-05-05

### 🐛 Bug Fixes
- Fix(canvas+ui): cron side panel, neutral border, uptime fallback, ([6a9e912](https://github.com/sislelabs/kuso/commit/6a9e91226e8b78bfec5cf9871dd806f2f625b35a))

### 🧹 Chores
- Chore: post-review batch 2 — backup default, golden tests, delta ops, shared-addons doc ([cc7111f](https://github.com/sislelabs/kuso/commit/cc7111f3ed180b0d94e9a99c94bf3919ed059393))

## [0.8.1] — 2026-05-05

### ✨ Features
- Feat: mobile UX + cron edit overlay + CLI parity for v0.8 ([d264704](https://github.com/sislelabs/kuso/commit/d264704baec7aceb8ffede29744fe4c3ae00e958))
- Feat: cron canvas node + friendly schedule picker + MinIO addon ([b80665c](https://github.com/sislelabs/kuso/commit/b80665cd387f417846520f29db7ae6c5561e2df4))

### 🧹 Chores
- Chore: import other-agent changes — informer cache + docs + LE-prod default ([738bd74](https://github.com/sislelabs/kuso/commit/738bd74781140c26e59bf7e598b782ea6351bf8d))

## [0.8.0] — 2026-05-05

### ✨ Features
- Feat(services): internal-only toggle skips Ingress ([c2ec390](https://github.com/sislelabs/kuso/commit/c2ec3907816393031f238c78bd8b166675b6dc2a))

## [0.7.56] — 2026-05-05

### ✨ Features
- Feat: canvas custom-domain URL + project-level always-on toggle ([f226f6c](https://github.com/sislelabs/kuso/commit/f226f6c6e60daba9752366a93b813a108dc253c8))

## [0.7.55] — 2026-05-05

### ✨ Features
- Feat(addons): instance dropdown lists registered shared servers ([5274e10](https://github.com/sislelabs/kuso/commit/5274e10739beab5702faa7e838f1da888167aef6))

## [0.7.54] — 2026-05-05

### ✨ Features
- Feat(addons): backup schedule + retention via API + UI ([f054ee7](https://github.com/sislelabs/kuso/commit/f054ee7988e773fef4b7569afddcc4e291079be5))

## [0.7.53] — 2026-05-05

### 🐛 Bug Fixes
- Fix(s3-backup): restore reads conn from <release>-conn Secret ([d857ab3](https://github.com/sislelabs/kuso/commit/d857ab3b8f757f1fd17324e06770de488087752f))
- Fix(s3-backup): three bugs found while testing against a self-hosted S3 ([15582b2](https://github.com/sislelabs/kuso/commit/15582b2384283fa8ec56813408fa6b29f78d2868))

## [0.7.52] — 2026-05-05

### 🐛 Bug Fixes
- Fix(envvars): reserve PORT / HOSTNAME / KUBERNETES_* ([61aed3e](https://github.com/sislelabs/kuso/commit/61aed3ede3fa13a48e3c1646f8d39296ecfd47e2))

## [0.7.50] — 2026-05-05

### ✨ Features
- Feat(crd): allow KusoEnvironment.spec.additionalHosts ([49fa230](https://github.com/sislelabs/kuso/commit/49fa230bae94e13e77c4b845b258ad699b7eebe2))
- Feat(domains): end-to-end custom domain support ([570037c](https://github.com/sislelabs/kuso/commit/570037ce3985f2c49dc9211984efe72204f3c06f))

## [0.7.49] — 2026-05-05

### 🐛 Bug Fixes
- Fix(settings): persistent save errors + add/remove domains list ([a720c35](https://github.com/sislelabs/kuso/commit/a720c350355db6f553b4a7e8131b8025cf7fd83b))

## [0.7.48] — 2026-05-05

### Other
- Ui(buttons): lighten primary CTA in light mode ([71efc44](https://github.com/sislelabs/kuso/commit/71efc44002ec50a27308b204a9304e8b50a11db2))

## [0.7.47] — 2026-05-05

### 🐛 Bug Fixes
- Fix(invite): generalize parsePathname so /invite/<token> resolves ([d646187](https://github.com/sislelabs/kuso/commit/d646187dec1c1849db265848f05179f94c044816))

## [0.7.46] — 2026-05-05

### 🐛 Bug Fixes
- Fix(invite): read token from URL pathname, not Next's build placeholder ([dbf716b](https://github.com/sislelabs/kuso/commit/dbf716b3ae284ea75c1ca8798269f6935b97bcb7))

## [0.7.45] — 2026-05-04

### 🐛 Bug Fixes
- Fix(envvars): keep PORT in the ref picker ([6234990](https://github.com/sislelabs/kuso/commit/6234990699c532b87780bd37cf970a79a4150181))

## [0.7.44] — 2026-05-04

### ✨ Features
- Feat: service display name + slim env-ref picker ([2cf631b](https://github.com/sislelabs/kuso/commit/2cf631b4fcce999309d2c5d93c758daab84f2bea))

## [0.7.43] — 2026-05-04

### ✨ Features
- Feat(canvas): drag-to-connect + PUBLIC_URL/PUBLIC_HOST refs ([25332ed](https://github.com/sislelabs/kuso/commit/25332ed1828735bdd9f4808e5ece9358353a5d8e))

## [0.7.42] — 2026-05-04

### ✨ Features
- Feat(updates): add manual "Check for updates" button ([4ee5653](https://github.com/sislelabs/kuso/commit/4ee56539098f5c34234d73f2c1cc7b2c5fec1107))

## [0.7.41] — 2026-05-04

### 🐛 Bug Fixes
- Fix(projects): propagate service-level port + envVars to environments ([cd594bb](https://github.com/sislelabs/kuso/commit/cd594bb1f48ffe7ef294f6fc9a897ea729796bd5))

## [0.7.40] — 2026-05-04

### ✨ Features
- Feat(builds): supersede in-flight builds when a new one starts ([7e03acf](https://github.com/sislelabs/kuso/commit/7e03acf442713328ddd49ae5d07354e5822c9339))

## [0.7.39] — 2026-05-04

### 🔨 Refactors
- Refactor: split monoliths + extract db helpers ([eed3d98](https://github.com/sislelabs/kuso/commit/eed3d981ffbe385637a050bcfa769f873a6195d2))

## [0.7.37] — 2026-05-04

### Other
- Ui(canvas): uptime in header (bigger), build line in footer next to replicas ([3e5c702](https://github.com/sislelabs/kuso/commit/3e5c702eea7aa7808e81ff44d9b41828be148197))

## [0.7.36] — 2026-05-04

### Other
- Ui: notification click-through, service node build line, square inputs ([ff253e7](https://github.com/sislelabs/kuso/commit/ff253e75236a5dd92f5fd9a2c9ed49b7b05191ca))

### ✨ Features
- Feat(builds): multi-language toolchain detection + nixpacks default ([9c7d5ea](https://github.com/sislelabs/kuso/commit/9c7d5eae4cb0706aff1c9e231240b21196c53806))

### 🐛 Bug Fixes
- Fix(builds): bake GOTOOLCHAIN into Dockerfile via sed (kaniko ignores --env at runtime) ([e473b28](https://github.com/sislelabs/kuso/commit/e473b281e76d7f5f46357d0ffae5c3ed7d12efe9))

## [0.7.34] — 2026-05-04

### 🐛 Bug Fixes
- Fix(builds): pin GOTOOLCHAIN to detected go.mod version ([187cb54](https://github.com/sislelabs/kuso/commit/187cb548504178069da323cf4e3aaf56b1decc3c))

## [0.7.33] — 2026-05-04

### Other
- Canvas: fold latest-build state into service-node color ([581ddd5](https://github.com/sislelabs/kuso/commit/581ddd5e4061bbfec4464c290525df906c0613b7))

## [0.7.32] — 2026-05-04

### 🐛 Bug Fixes
- Fix(canvas): zero-replicas wins over stale phase=building (showed yellow on failed services) ([d1449f2](https://github.com/sislelabs/kuso/commit/d1449f2c0556ee206e21868ed8636a2196968c9d))

## [0.7.31] — 2026-05-04

### Other
- Ui+build: failed canvas state, building yellow, input bg, themed toaster, nixpacks Go ([37fb249](https://github.com/sislelabs/kuso/commit/37fb249f24a822e41b897c9de72192ad12dad571))

## [0.7.30] — 2026-05-04

### Other
- Ui: default Button variant is now sage (positive action) ([f0a523e](https://github.com/sislelabs/kuso/commit/f0a523e132f31b0483d0712c2421456681f4538b))

## [0.7.29] — 2026-05-04

### Other
- Ui: drop ACTIVE pill, replicas color by load, add uptime + addon info ([bc9477a](https://github.com/sislelabs/kuso/commit/bc9477a52ff37c8f279682d5e467cbe947ee560f))

## [0.7.28] — 2026-05-04

### Other
- Ui: orange (#EB6534) is now the universal accent ([f6c65c0](https://github.com/sislelabs/kuso/commit/f6c65c0c4723c5b9ebe5f2ba9fb7272892014226))

## [0.7.27] — 2026-05-04

### Other
- Ui: warm near-black ground (#131200) + slate/sage accents + orange action ([af43acd](https://github.com/sislelabs/kuso/commit/af43acd372c57cc4d422e743a9bb28144326376e))

## [0.7.26] — 2026-05-04

### Other
- Ui: midnight-navy (#011627) surfaces + half-height addon nodes ([cd14e5e](https://github.com/sislelabs/kuso/commit/cd14e5e978a361d02f7a4c93966a5e01b3a24c8b))

## [0.7.25] — 2026-05-04

### Other
- Ui: two-tier CTA system — orange primary, slate-blue secondary, thicker canvas borders ([17e59dc](https://github.com/sislelabs/kuso/commit/17e59dc7d2b416a4b010900306946810797eaec9))

## [0.7.24] — 2026-05-04

### Other
- Ui: solid CTAs use orange (palette complement), not slate-blue ([3b5b285](https://github.com/sislelabs/kuso/commit/3b5b2854ebb66b41d70233475e472031e7d650f6))

## [0.7.23] — 2026-05-04

### Other
- Ui: solid CTAs use slate-blue + cream, not pale periwinkle ([cdd0b08](https://github.com/sislelabs/kuso/commit/cdd0b08dbdf9fbee164463d6fcd6c05962ee59ea))

## [0.7.22] — 2026-05-04

### Other
- Ui: define --border-strong + brighten dark-mode border tokens ([61d72e2](https://github.com/sislelabs/kuso/commit/61d72e2dfa14a8756d991ae6601b240e124c9297))

### 🐛 Bug Fixes
- Fix(install): apply deploy/prometheus.yaml so the Metrics tab populates ([4846110](https://github.com/sislelabs/kuso/commit/4846110ca9a741eda23c609028167843af1b5c77))

## [0.7.21] — 2026-05-04

### Other
- Ui: full-palette dark theme + fixed-height canvas nodes ([f21f2f9](https://github.com/sislelabs/kuso/commit/f21f2f93cec55c4a9e866e57c73c76648fbec9aa))

## [0.7.20] — 2026-05-04

### 🐛 Bug Fixes
- Fix(auth): block app-shell render synchronously for pending users (was flashing settings/popovers) ([a82eb50](https://github.com/sislelabs/kuso/commit/a82eb50e552607c11f426e7f00f78bf5b3544928))

## [0.7.19] — 2026-05-04

### Other
- Release speed + first-OAuth-admin + auto-LE-prod + aubergine palette ([78c8182](https://github.com/sislelabs/kuso/commit/78c8182914596bc63b1ef155fa6f45bfd9a1aae1))

### 🧹 Chores
- Chore: track build/{updater,backup}/ Dockerfile sources (was being swept by /build/ ignore) ([ea5e20f](https://github.com/sislelabs/kuso/commit/ea5e20f79e92c9f9199863e477eba9f9e44fc47e))

## [0.7.18] — 2026-05-04

### 🐛 Bug Fixes
- Fix(config): /api/auth/methods detects GitHub via App fallback too ([fb6e60d](https://github.com/sislelabs/kuso/commit/fb6e60def648e39e32013e2b092e8c83a44c3605))

## [0.7.17] — 2026-05-04

### Other
- Security: close cross-tenant + admin authz gaps from full-project review ([d152f47](https://github.com/sislelabs/kuso/commit/d152f47068bf6b75f15d1ed5219c480ac2eea565))

### ⚡ Performance
- Perf: tier-2 scalability fixes (logdb split, build cap, operator concurrency, registry gc) ([87c24a9](https://github.com/sislelabs/kuso/commit/87c24a9cd8ee15c74ce81bb4b7e5157818659072))
- Perf: tier-1 scalability fixes (Describe cache, build dedup, async webhook) ([4623290](https://github.com/sislelabs/kuso/commit/46232905f65ace78563c438ed1ac1182399f347e))

### ✨ Features
- Feat(web): brand-aligned palette derived from kuso logo ([34ff1e4](https://github.com/sislelabs/kuso/commit/34ff1e494a5a26b15f68fdd889638fea7cb24439))

### 🐛 Bug Fixes
- Fix(release): retry gh release create on transient 502s ([77db565](https://github.com/sislelabs/kuso/commit/77db565262e5aa5731407d39b1c489fe83fae9cc))
- Fix(release): two-phase GH release upload with retries (resists transient 404/422) ([1d5f3e5](https://github.com/sislelabs/kuso/commit/1d5f3e533324d7a7ddc47c0c619873a4df54eefa))
- Fix(auth,install): GitHub sign-in works without re-pasting creds, HTTP→HTTPS redirect ([aef449f](https://github.com/sislelabs/kuso/commit/aef449fcb35a2d31a7deaf3dd0cf46c878b7a436))
- Fix(release): resolve OPERATOR_VERSION before writing release.json ([2eabe1e](https://github.com/sislelabs/kuso/commit/2eabe1ecc13c1296f753155bdb8c5fc82f86630d))

## [0.7.16] — 2026-05-04

### 🐛 Bug Fixes
- Fix(release): query ghcr for latest existing operator tag (was guessing wrong) ([aff7f44](https://github.com/sislelabs/kuso/commit/aff7f44f98cb06c9a638e76686c415b9229c2fc3))
- Fix(release): pin operator image to last actually-built tag ([569a11b](https://github.com/sislelabs/kuso/commit/569a11b2754d829f99ab9f8fb54c93acdfe5d0fc))

## [0.7.15] — 2026-05-04

### ✨ Features
- Feat(updater): bake updater image into release.json + handle nil RawPost body ([80d7838](https://github.com/sislelabs/kuso/commit/80d783824f762f6e6adf24309e39a2d4c92fec04))

## [0.7.14] — 2026-05-04

### ✨ Features
- Feat(updater): support pinned --version on kuso upgrade + add kuso github configure ([8c1fe3e](https://github.com/sislelabs/kuso/commit/8c1fe3ed6e4766d1959c3f5bd0c5372bd7e5e328))

## [0.7.13] — 2026-05-04

### Other
- Release tooling — CI workflow, dry-run, CHANGELOG, cleaner Makefile ([a59bf1f](https://github.com/sislelabs/kuso/commit/a59bf1f12a25aa0fedb3070f732ce2b1811da247))

### 🐛 Bug Fixes
- Fix(release): npm fallback in release.sh + npm cache in CI ([982f820](https://github.com/sislelabs/kuso/commit/982f820aca83cade170557db8f6ef9518bb206e2))
- Fix(release): use --unreleased not --current for GH notes ([607bc15](https://github.com/sislelabs/kuso/commit/607bc159e7a84605b87aa379ae7a070aefe4ced1))
- Fix(release): gate /healthz check behind dry-run too ([2e25a2c](https://github.com/sislelabs/kuso/commit/2e25a2c357ca4daaa02c3a1083b7dca9dcb7a8b4))

## [0.7.12] — 2026-05-04

### Other
- Install.sh: point users to /settings/github for App setup ([a592663](https://github.com/sislelabs/kuso/commit/a5926636fc0e0ec623f1b98abac191998161e072))

## [0.7.11] — 2026-05-04

### Other
- Go.sum: add transitive deps for remotecommand exec (spdystream, flowrate) ([29a9ecb](https://github.com/sislelabs/kuso/commit/29a9ecb932d3cdd84e82de2c4eccf3109267690a))

### ✨ Features
- Feat: v0.3.4 — fix builds, persist canvas, bulk env editor, editable settings ([05956ef](https://github.com/sislelabs/kuso/commit/05956efcde861b1f4ff1a474e75199c3d8eff1bb))
- Feat(web): v0.3.3 — drop left sidebar, fold admin items into user menu ([7d6956d](https://github.com/sislelabs/kuso/commit/7d6956d5fbd79d2330c6e3f367a2abec73bd99f0))
- Feat(web): v0.3.2 — overlay sharpness, denser dropdowns, slim sidebar, profile + projects refresh ([1291906](https://github.com/sislelabs/kuso/commit/12919060c94887d8ba3234b8309ddd0661f4124e))
- Feat(web): canvas-only project view, right-click menus, labels-only nodes ([84a032a](https://github.com/sislelabs/kuso/commit/84a032ac8a3d75a2a0d18fe046f1f7a7615c38a8))
- Feat(web): header-as-nav + servers in nav + icon-rail sidebar ([8baa90a](https://github.com/sislelabs/kuso/commit/8baa90a6e79f28cf7216346a07eedb5d3896ada2))
- Feat(web): service overlay panel — clicking a service opens an in-page sheet ([6a69830](https://github.com/sislelabs/kuso/commit/6a698302db8df962a735d1769779b936819d0a12))

### 🐛 Bug Fixes
- Fix(cli,install): honor KUSO_INSECURE for staging certs + surface reseeded GitHub App ([4f505a5](https://github.com/sislelabs/kuso/commit/4f505a55c70779dfe3d4d9edf1d0314404fd38aa))
- Fix(install): default KUSO_REF=main and die on CRD failures ([581d2ca](https://github.com/sislelabs/kuso/commit/581d2ca848cf87342024be5dc609d2c86fc97d00))
- Fix(web): cookie wins over localStorage so post-OAuth handoff isn't blocked by stale token ([d797c2d](https://github.com/sislelabs/kuso/commit/d797c2d58f1d541955f5e1010785acd40ee50c30))
- Fix(web): service URL uses short name, canvas zoom + scroll + minimap, sidebar params ([ed7ef7c](https://github.com/sislelabs/kuso/commit/ed7ef7cdee8f154cc1589bfc6a0315ff93a26556))
- Fix(web): read dynamic route params from pathname, not the static-export placeholder ([5408dc8](https://github.com/sislelabs/kuso/commit/5408dc8a24ece58a4527b8a2aac2f1380948d4e7))
- Fix: repo-picker search + dynamic-segment SPA routing ([8962b75](https://github.com/sislelabs/kuso/commit/8962b75641511f2438a10a8bf4442d1ad7ffd986))
- Fix(web): match server's GithubInstallation wire shape ([f91c379](https://github.com/sislelabs/kuso/commit/f91c3795db89443ec6d758213e6fb4ee50ddfcc6))
- Fix(spa): resolve Next.js export layout for /projects/new + sibling routes ([7075041](https://github.com/sislelabs/kuso/commit/7075041640aeef8ed52d4f222bee3cef1d6e5df1))
- Fix(web): hydrate JWT from cookie on first load after OAuth callback ([ad5c078](https://github.com/sislelabs/kuso/commit/ad5c07820c850e8ddacf724dcb01d3515dcafd91))

### 📝 Docs
- Docs: extend CLAUDE.md with architecture cheatsheet + active roadmap ([e58079e](https://github.com/sislelabs/kuso/commit/e58079e9dba3e054dbdf31c3afb3d9f3de4466ad))

## [0.2.1] — 2026-05-02

### ✨ Features
- Feat(web): Phase H - cmd palette + landing page ([d678d0b](https://github.com/sislelabs/kuso/commit/d678d0b159f72fd866f794547a7d9b0dbe2aac94))
- Feat(web): Phase G - canvas (React Flow) ([bbc6e0c](https://github.com/sislelabs/kuso/commit/bbc6e0c8af4ae840c99e38909d451dd334624dcf))
- Feat: Phase F - project creation fast path + Next default cutover ([94ac383](https://github.com/sislelabs/kuso/commit/94ac3839167efc55ea3f7e7fc06f5f479799bef6))
- Feat: Phase E - backend additions + var-ref parser ([5a74def](https://github.com/sislelabs/kuso/commit/5a74def4843fcfc759a5698edc78af7498382bc3))
- Feat: Phase D - WebSocket log streaming ([4ac29e2](https://github.com/sislelabs/kuso/commit/4ac29e2a62ea699baae0336ddbfc5cec892de318))
- Feat(web): Phase C - project/service detail, env vars editor, activity, settings ([6b9610a](https://github.com/sislelabs/kuso/commit/6b9610a1d60f8243a4dbfbc617ad7fbdd982ba4d))
- Feat(web): Phase B - app shell + projects list ([6805688](https://github.com/sislelabs/kuso/commit/68056880f00054e64d37df4518c6abe84a0720b7))
- Feat(server-go): dual-embed legacy + next dists, KUSO_FRONTEND switch ([18c42eb](https://github.com/sislelabs/kuso/commit/18c42ebf141daa4446796ca12d1d284959eae024))
- Feat(web): login page with local + GitHub + OAuth2 sign-in ([a8326e5](https://github.com/sislelabs/kuso/commit/a8326e5cfe0878eb290cc3e34786a876088ce9d0))
- Feat(web): AuthGate component and (app) layout ([7f4f3ea](https://github.com/sislelabs/kuso/commit/7f4f3ea9c0e4999c3de0dea8239c596f30db162e))
- Feat(web): auth feature - api, schemas, useSession/useLogin/useSignOut ([92c14ab](https://github.com/sislelabs/kuso/commit/92c14abec586573bd1bef4419eba6761c681f685))
- Feat(web): Logo and ErrorBoundary shared components ([aa76acb](https://github.com/sislelabs/kuso/commit/aa76acb65074edc047d7c0b801e6d112c39084ae))
- Feat(web): port shadcn primitives from reference-app ([51690d4](https://github.com/sislelabs/kuso/commit/51690d48cfdce6f45bc0d30571a86b02625ddb3c))
- Feat(web): api-client wrapper with JWT injection and ApiError ([63882c6](https://github.com/sislelabs/kuso/commit/63882c64429364fbe613061404e2b594df2af0b1))
- Feat(web): root layout with fonts, theme, query client, toaster ([06c5f2f](https://github.com/sislelabs/kuso/commit/06c5f2f967ed7cec20c804e598da886a1c8599d2))
- Feat(web): tailwind 4 + design tokens + cn helper ([d77122b](https://github.com/sislelabs/kuso/commit/d77122bcae2eac97c98ce513a0b825a17c508b91))
- Feat(web): initialize Next.js 16 project scaffold ([160c8e9](https://github.com/sislelabs/kuso/commit/160c8e904c5754d59a8274a90e9f743466ed7333))

### 👷 CI
- Ci: add web/ build job; switch web embed to all: prefix ([da69394](https://github.com/sislelabs/kuso/commit/da69394fc5bbbf34ebd25142083a98e8a98ce72c))

### 📝 Docs
- Docs: README updates for web/ frontend ([6980ac9](https://github.com/sislelabs/kuso/commit/6980ac9643a4a4aaab0463c6110d03277699b8e6))
- Docs: implementation plan for Phase A (web/ scaffold + auth) ([33e27dc](https://github.com/sislelabs/kuso/commit/33e27dc7e6bf0cac6ee3e6890d46b88725b0d9fb))
- Docs: spec for Next.js frontend rewrite with Railway-style UX ([60a9a67](https://github.com/sislelabs/kuso/commit/60a9a67b42dc99bdd0788aa020744329ca3a971e))

### 🧹 Chores
- Chore: delete Vue legacy frontend; collapse dual-embed to single dist ([695d31b](https://github.com/sislelabs/kuso/commit/695d31be419cac9344a758843d9fa443b8628d4e))

## [0.2.0] — 2026-05-02

### Other
- Hack/install.sh: point at deploy/server-go.yaml + Go image ([ebebf8f](https://github.com/sislelabs/kuso/commit/ebebf8f51d13abe5897c8efcb08bc8e06a7afc9e))
- Cli: --yes flag on destructive deletes + --expires-at alias on token create ([e020f28](https://github.com/sislelabs/kuso/commit/e020f282b906630e14a9a8a5ceaf5f71049aefb2))
- Rewrite: prismaTime adapter + admin bootstrap + Hetzner cutover ([8676123](https://github.com/sislelabs/kuso/commit/8676123a95c068a2640fd2aec5816e02413005d8))
- Rewrite: phases 18-22 admin tokens + audit + events + cleanup + SPA ([22c019a](https://github.com/sislelabs/kuso/commit/22c019aff6b9afdaf845ff9c0d90ec48273c515a))
- Rewrite: phases 16-17 github admin endpoints + OAuth sign-in ([23e5b1a](https://github.com/sislelabs/kuso/commit/23e5b1a4734d90815c5098786cc7ed787360a4b7))
- Rewrite: phases 14-15 groups CRUD + notifications ([b3d964e](https://github.com/sislelabs/kuso/commit/b3d964e20155f74198783e4ffdbf11b9e47b7b9b))
- Rewrite: phases 11-13 addons + users CRUD + roles CRUD ([9ab6355](https://github.com/sislelabs/kuso/commit/9ab63551deb213bfa66e7c297491ce4a7f72010d))
- Rewrite: phase 9 config service + phase 10 status service ([cf6f7f8](https://github.com/sislelabs/kuso/commit/cf6f7f8d068cb398dfe24dd3de495f2f88d3a479))
- Rewrite: phase 7 logs + phase 8 admin CRUD + container fixes ([66726e3](https://github.com/sislelabs/kuso/commit/66726e3e0da977b98512b1d247617400aba7abb3))
- Rewrite: phase 6 GitHub App + webhook (push/PR dispatch) ([6d0d318](https://github.com/sislelabs/kuso/commit/6d0d318e4c2c456de96226d8bf6982f6374019ef))
- Rewrite: phase 5 builds (KusoBuild lifecycle + status poller) ([fa6ba6d](https://github.com/sislelabs/kuso/commit/fa6ba6dff851e6fe45d287af474895537c016daa))
- Rewrite: phase 4 secrets + secretsRev (race-free) ([e997d7b](https://github.com/sislelabs/kuso/commit/e997d7bcdf76fcbf514cc8c8106b9d9dfb21f7af))
- Rewrite: phase 3 projects + services + env CRUD ([191cace](https://github.com/sislelabs/kuso/commit/191cace41184cbe522f9e69e9b387736a2cc9c09))
- Rewrite: phase 2 db + auth (login + JWT) ([f35b98e](https://github.com/sislelabs/kuso/commit/f35b98e907495ee17b584cf4a403b07a91e73ea2))
- Rewrite: phase 1 kube client + typed CRD wrappers (#2) ([ad803b2](https://github.com/sislelabs/kuso/commit/ad803b266f5a46284b9db740a5f3b9a8f4655a7d))
- Rewrite: phase 0 scaffold for Go server (server-go/) (#1) ([2a22a3f](https://github.com/sislelabs/kuso/commit/2a22a3ff5c5cd9009ef794998c66f9784b216215))
- Server(v0.2): preview env TTL cleanup reconciler (Phase 6) ([10b87ca](https://github.com/sislelabs/kuso/commit/10b87cab16adce95d34feb5a364da31ae479b6b4))
- Cli + mcp(v0.2): project/service/env/addon surface (Phase 5) ([4f6b259](https://github.com/sislelabs/kuso/commit/4f6b259f5283982e361d74be548ff1cb69070d8d))
- Client(v0.2): projects-first UI redesign (Phase 4) ([7f27a9b](https://github.com/sislelabs/kuso/commit/7f27a9b4dd896f51c71f0fafb0a17006ae11803c))
- Server(v0.2): GitHub App integration (Phase 3) ([62d3153](https://github.com/sislelabs/kuso/commit/62d3153f2480289a3b11e29ea2f26643c0c41a20))
- Server(v0.2): add projects API surface (Phase 2) ([70c1e4a](https://github.com/sislelabs/kuso/commit/70c1e4accc793d2ad458d389da33959c2c42f575))
- Operator(v0.2): replace pipelines/apps CRDs with projects/services/envs/addons ([f69ba4f](https://github.com/sislelabs/kuso/commit/f69ba4fdb5d6a313bd944834fa2948eb5e26f209))

### ✨ Features
- Feat: PATCH /api/projects, buildpacks+static runtimes, OAuth tests, backup, multi-tenancy ([fcd3ada](https://github.com/sislelabs/kuso/commit/fcd3ada2d58019501acdf9050cdc1d45abdb7b83))
- Feat: nixpacks build strategy + correct kaniko paths + helm finalizer name ([338db2c](https://github.com/sislelabs/kuso/commit/338db2cd81c45867a57809320d7fe2475759998d))
- Feat(secrets): per-environment scoping with auto pod-roll on value changes ([f17285b](https://github.com/sislelabs/kuso/commit/f17285ba9f0a5b9e892b3e9563059ffd9ca5714f))
- Feat: install.sh polish + kuso token CRUD + kuso logs ([0335bc2](https://github.com/sislelabs/kuso/commit/0335bc2e5693ad72d65ec2e2aa96e4b82609ec30))
- Feat(cli,server): full e2e via CLI — project to running URL with secrets ([3204342](https://github.com/sislelabs/kuso/commit/3204342f9534411c42d986796d19b79c2c606e4f))
- Feat(builds,ui): kuso build pipeline end-to-end (Phase A) ([b2761c1](https://github.com/sislelabs/kuso/commit/b2761c19db3fed89057c069dd90a143a0c985428))
- Feat: end-to-end install — Hetzner, ghcr images, hello-world deploy ([c9c3fa6](https://github.com/sislelabs/kuso/commit/c9c3fa6703bc73f5e748e8a4db1c7be0db99f2ca))
- Feat(cli): add agent-friendly 'kuso get' command tree ([58ab004](https://github.com/sislelabs/kuso/commit/58ab00485c060f31b68c826839037e7c8e5653d9))
- Feat(mcp): add restart_app and tail_logs tools ([4112060](https://github.com/sislelabs/kuso/commit/41120606ed926be5255c12401e5f80da1185dcbe))
- Feat(mcp): add list_apps, describe_app, troubleshoot_app ([1ce2a5d](https://github.com/sislelabs/kuso/commit/1ce2a5d435f8af00e9ad7fde5bf63f696d4bbf71))
- Feat(mcp): scaffold kuso-mcp Go module ([06826b9](https://github.com/sislelabs/kuso/commit/06826b9f5d7dbb1f2431b214a3fc344b602153c9))

### 🐛 Bug Fixes
- Fix(oauth): drop HttpOnly on JWT cookie; seed kuso-github-app from install.sh ([2709c75](https://github.com/sislelabs/kuso/commit/2709c755aa6ceaf7c59294b9ced5729926af5932))
- Fix: preview env survives PR sync + image gets promoted onto it ([cdb6c09](https://github.com/sislelabs/kuso/commit/cdb6c098d43bd4444510c5667fec14ae5ee6214d))
- Fix: build poller status patch + CLI env list/set/unset response shape ([3559c2f](https://github.com/sislelabs/kuso/commit/3559c2f826f720c9775823bd469c20f37fcb963e))
- Fix(db): cascade Audit + Token + group + GithubUserLink rows on user delete ([8088e6f](https://github.com/sislelabs/kuso/commit/8088e6f166a72a88864fa8fa39a230a3cfebf712))
- Fix(secrets): race-free single-key upsert/remove ([dfa37c9](https://github.com/sislelabs/kuso/commit/dfa37c963938a45a820945be071bdf160a5f6551))
- Fix(install.sh): create kuso namespace before applying registry ([954c0fe](https://github.com/sislelabs/kuso/commit/954c0fe8fc966ab53c1c18e04cd581c459356587))
- Fix(server,deploy): GitHub App install callback + secret wiring ([5e4bfb3](https://github.com/sislelabs/kuso/commit/5e4bfb3a7d86f2d666a93067ba5ac41fe605f494))
- Fix(addons,server): connection-secret naming + env merge-patch (Phase 7 smoke) ([375e06f](https://github.com/sislelabs/kuso/commit/375e06f717e5f3c72cd295236d0b1f84901432da))
- Fix(server): three bugs in the first-boot config path ([8080e38](https://github.com/sislelabs/kuso/commit/8080e3833876338ddb7cbe078cb0c0b446e2bc98))
- Fix(client): blank UI on first load — four bugs in one chain ([148293b](https://github.com/sislelabs/kuso/commit/148293b89709825b3e46e58d4c5d66a678ec81c4))
- Fix: complete rebrand cleanup — kuso-dev -> sislelabs, add VERSION stubs ([e310103](https://github.com/sislelabs/kuso/commit/e31010385e05856fc53bcdbe8c1796da3d454c70))

### 👷 CI
- Ci: add per-subproject GitHub Actions workflow ([76cdff3](https://github.com/sislelabs/kuso/commit/76cdff3d9bae4cc1b449b177b6190cd8eaff63ff))

### 📝 Docs
- Docs: workflow reference + live test plan for Go server cutover ([41c5eb2](https://github.com/sislelabs/kuso/commit/41c5eb2140d6a160dbcc144cf4c50d8cc9ef5fbb))
- Docs: rewrite spec for NestJS → Go server port ([d574f4f](https://github.com/sislelabs/kuso/commit/d574f4f7aedd7eb6dd29322c4ebff54ed4c18742))
- Docs: v0.2 design — projects, not pipelines (Phase 0) ([2dd5860](https://github.com/sislelabs/kuso/commit/2dd5860df48cb009901912368f6caf1f8023b7ed))
- Docs: seed PRD, REBRAND notes, and .claude/skills ([4937a24](https://github.com/sislelabs/kuso/commit/4937a249b808717f1af7000acd4b476b30066b18))

### 🔨 Refactors
- Refactor: purge v0.1 modules — apps/pipelines/deployments/repo/addons (Phase C) ([b939f06](https://github.com/sislelabs/kuso/commit/b939f06b131a935822241efe4de0b273da0ff5b9))
- Refactor: rewrite all upstream asset refs to sislelabs/kuso-* paths ([89bf4c8](https://github.com/sislelabs/kuso/commit/89bf4c8843881958108d5ae821aeb33c9f9ffab1))

### 🧪 Tests
- Test(operator): add CRD dry-run smoke test on kind (3b) ([d55522a](https://github.com/sislelabs/kuso/commit/d55522ad1f3ef34e55ef106e833e045ca681a163))
- Test(mcp): add stdio integration test suite (3a) ([6671f36](https://github.com/sislelabs/kuso/commit/6671f363ef39212b253c2ab069320b796f32d96f))

### 🧹 Chores
- Chore: extend finalizer sweep to KusoBuild + bump server to v0.2.0-rc10 ([196ba3a](https://github.com/sislelabs/kuso/commit/196ba3aedd45060c610f5dff657203a12be6f81e))
- Chore: close remaining gaps — finalizer sweep, runtime gate, dead CLI ([46e0906](https://github.com/sislelabs/kuso/commit/46e09064ee2388273665226094f0fa7786313591))
- Chore(deploy): drop ghcr-pull secret — kuso-server-go is public on GHCR ([9a5bfd5](https://github.com/sislelabs/kuso/commit/9a5bfd5aecb62fe5f3e375b7bd7eb32b6007da3c))
- Chore(deploy): repoint manifests at GHCR Go image + add ghcr-pull doc ([648bf33](https://github.com/sislelabs/kuso/commit/648bf338a1170182296ccc98a8c2d21000614332))
- Chore: delete TS server, repoint helm chart + CI at server-go ([98db71e](https://github.com/sislelabs/kuso/commit/98db71ea3ce7eba016ca5f1754fb1c1cbb552bf6))
- Chore: bootstrap kuso monorepo ([78dce62](https://github.com/sislelabs/kuso/commit/78dce62181a735bd7a2554b24c5faabaa19b2aa4))

<!-- generated by git-cliff -->

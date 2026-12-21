# findJobs Postman tests

## Import and run

1. Start the local stack as described in the [project README](../../README.md).
2. Import [the collection](findJobs.postman_collection.json) and [the environment](findJobs%20Local.postman_environment.json). Select **findJobs Local**. The default `base_url` is `http://localhost:8081`.
3. Run **API Smoke** in the functional Collection Runner. It needs no credentials or seeded jobs. It checks liveness, database readiness, public endpoints, and expected 400, 401, and 404 responses.
4. Open **API Requests** for the full route catalog. Select requests for the workflow you want to exercise and fill in its environment variables. For write requests, use disposable data, set `allow_mutations` to `true` during the test, then reset it to `false`.

To run the smoke tests from a terminal with Newman installed, run the following from the repository root.

```powershell
newman run "docs/postman/findJobs.postman_collection.json" -e "docs/postman/findJobs Local.postman_environment.json" --folder "API Smoke"
```

Each request checks its expected HTTP status and response media type. JSON API responses also check the common envelope. Search requests check pagination fields. Set `max_response_ms` to a positive number to add a per-response latency assertion.

## Sessions and test data

- For a signed-in request, sign in to your test portal and copy the `jp_session` cookie value into the local `session_id` variable. When the frontend uses `__Host-jp_session`, use its value. You can also exchange a fresh, unused IAM code by entering it in `iam_code` and sending **Exchange the IAM login code for a session**. That request stores `session_id` in the selected environment on success. Keep real cookie values and login codes in local variables.
- Use separate test identities for candidate, recruiter and platform admin workflows. Fill `recruiter_session_id` with the recruiter’s cookie and `admin_session_id` with the cookie for a user configured in `PLATFORM_ADMIN_IDS`. Company management requests use `session_id` and require the applicable company role.
- If you receive a consent-related 403, run **Legal documents the user still has to accept**. The request fills `consent_doc_id` and `consent_version` for the first required document. Send **Accept or withdraw a legal document** with `status: accepted` and repeat for each remaining document. To complete consent for the recruiter, temporarily use the recruiter’s cookie as `session_id`.
- For job details, set `job_id` from search results. Recruiter requests use `managed_job_id`. **Publish a job** fills the managed job ID and available share hash. The default free listing is unlisted and needs an imported GeoNames city for `location_id`. Use an existing External listing for `external_job_id` and an eligible Easy Apply listing for `easy_apply_job_id`. For a populated public search workload, see the [development job seed](../../migrations/dev_seed/jobs.sql).
- Run the asset manifest request before fetching a versioned reference asset. It fills `asset_file` with the current skills filename when the variable is blank. Set `asset_file` manually to fetch another entry or clear it to refresh the default.
- Select local fixture files in **Body → binary** for image and résumé uploads. Set `image_mime_type` or `resume_mime_type` to match the file. For wallet top-ups, checkout and webhooks, use Razorpay test-mode fixtures. The webhook request takes the hex HMAC-SHA256 in `razorpay_signature`, computed over the exact body after variable substitution.

## Load and stress testing

Open the Postman desktop app, select a workload under **Performance**, and choose **Run → Performance**. Use the local run method for `localhost`. First run one virtual user and check the responses, then apply a profile. Each virtual user repeats the selected requests in order. [Postman performance configuration](https://learning.postman.com/docs/tests-and-scripts/performance-testing/performance-test-configuration/)

| Workload | Test data |
| --- | --- |
| **Public browse** | Anonymous jobs and company search, settings and stats. Seed representative search data for meaningful measurements. |
| **Candidate dashboard** | A consented `session_id` with a profile, saved jobs and application history. |
| **Recruiter applicants** | A consented `recruiter_session_id` and `managed_job_id` with representative applications. |
| **Public job detail** | An active public `job_id`. Repeated requests against the same job increment view counters. |
| **Public job share** | A valid `job_share_hash`. Repeated requests against the same job increment view counters. |

| Test | Starting profile |
| --- | --- |
| Load | **Fixed**, 5 virtual users for 3 minutes. Adjust to the expected traffic of the test environment. |
| Stress | **Ramp up**, 2 to 25 virtual users over 5 minutes. Increase the ceiling in a new run while latency and errors stay within your targets. |
| Spike | **Spike**, 2 base users to 25 peak users over 3 minutes. Check whether latency and errors recover afterward. |

These are starting settings to enter in the runner. Record requests per second, p95 latency, HTTP 429s, 5xx responses and assertion failures. The Go API rate-limits per client IP. Its code defaults are `RATE_LIMIT_RPM=100` and `RATE_LIMIT_BURST=20`. A local load generator shares one IP across its virtual users, so 429s can dominate as soon as that bucket fills. For a backend capacity run, set those values above the intended request rate in an isolated test deployment. Use the deployment’s normal limits when measuring throttling.

For authenticated runs that need realistic session diversity, use a test data file containing a distinct session for each virtual user. Use the same column names as the environment variables, such as `session_id` and `recruiter_session_id`. Keep that file local. [Postman virtual-user data files](https://learning.postman.com/docs/tests-and-scripts/performance-testing/test-data/performance-test-data-files/)

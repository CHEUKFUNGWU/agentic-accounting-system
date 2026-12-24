# REQ-0035 P5 owner decisions

- Source ID: SRC-0029
- Received: 2026-12-24 (times are the owner's time zone, UTC+08:00)
- Provider: repository owner via chat
- Scope: the P5 real-browser gate, first-password enrollment, the PR #6 merge, and the seven owner-ratification / residual items in the [P5 phase evidence](../07-reviews/2026-12-19-req-0035-p5-phase-evidence.md#owner-ratification--residual-items)

## Original messages

The assistant's questions are summarized in English; the owner's replies are preserved verbatim.

1. 23:12. The assistant asked whether the real browser session should be run from a script on the owner's Mac or recorded as unverified. Owner:

   > 记为未验证

2. 23:14. The assistant noted that a fresh install seeds human principals with no password and offers no way to set one. Owner:

   > 加这个功能 第一个密码： 全新安装的系统，用户一开始都没有密码，也没有地方设置第一个密码，所以新装完没人能登录

3. 23:40. The assistant reported that PR #6 only waited on the merge decision. Owner:

   > 可以merge

4. 23:44. The assistant listed the seven residual items and recommended: accept items 1, 2, 3, 5 and 6; defer item 4 to its own requirement after P6; keep item 7 as recorded. Its message (original wording):

   > 我的建议：1、2、3、5、6 确认接受，4 延后到 P6 之后单独开需求，7 照现在记录。你可以逐项回我，或者说「按建议」。

   Owner:

   > 按建议

## Decisions

Observed, from the replies above:

- Real browser session: recorded as unverified. `build:web` and the HTTP login-to-logout flow against the Go backend pass (P5 evidence, follow-up run 2).
- First password: add a local operator command. Delivered as `aasd auth create-user` / `aasd auth reset-password` in PR #6 (P5 evidence, follow-up run 3).
- PR #6: merged into `main` on 2026-12-24 (merge commit `334a358`).
- Residual items 1, 2, 3, 5, 6: accepted as recorded. Item 1 is accepted for now, with the refactor onto `domain/workflow` kept as follow-up work.
- Residual item 4: deferred until after P6, as its own requirement (registered as candidate REQ-0037).
- Residual item 7: stays as recorded.

These decisions ratify P5 deviations and residuals. They do not change REQ-0035's status, approve P6, or approve REQ-0037 for implementation.

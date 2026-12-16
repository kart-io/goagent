// Package multiagent 在 workflow 之上提供多 Agent 预置模式与隔离契约：
// Sequential、Loop、RouterSupervisor 三个图构造器，ParallelStep 组合件，
// 结构化交接合同 HandoffPacket（C4）、子代理深度隔离与 HandoffTools、图节点隔离 IsolatedStep（C5）
// 以及独立对抗评审 AdversarialReview（C3）。
//
// 本包不引入独立运行时、调度器或消息投递，所有执行仍走 workflow、builder 与 tools；
// 构造器返回的 *workflow.Graph 只应直接交给 Compile 或 CompileDurable。
package multiagent

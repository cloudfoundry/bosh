package instance

func DeploymentAgent(m *Manager, deployment, agentID string) *Agent {
	return m.deploymentNameToDeployments[deployment].GetAgent(agentID)
}

func UnmanagedAgent(m *Manager, agentID string) *Agent {
	return m.unmanagedAgents[agentID]
}

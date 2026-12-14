import React from 'react';

export class ViewBoundary extends React.Component {
  state = { failed: false };
  static getDerivedStateFromError() { return { failed: true }; }
  componentDidCatch(error) { console.error('Roadmap rendering failed:', error); }
  render() {
    if (this.state.failed) return <div role="alert" className="error"><p>This roadmap view could not be displayed. Your saved request and roadmap are unchanged.</p><button onClick={() => this.setState({ failed: false })}>Reload view</button></div>;
    return this.props.children;
  }
}

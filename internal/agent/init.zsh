# Nova agent integration
# Sourced by non-interactive Zsh command shells. A child script can inherit
# the shims and change directories, so each build also checks its own cwd.
if [[ -o interactive || ( -z ${OPENCODE_SESSION_ID-} && -z ${CODEX_THREAD_ID-} && -z ${ANTIGRAVITY_CONVERSATION_ID-} ) ]]; then
  if [[ -n ${NOVA_AGENT_BIN-} ]]; then
    path=("${(@)path:#$NOVA_AGENT_BIN}")
    unset NOVA_AGENT_BIN
  fi
elif [[ -n ${ZSH_EXECUTION_STRING-} ]]; then
  typeset -g _nova_agent_dir=${${(%):-%x}:A:h}
  _nova_agent_path() {
    local dir=${PWD:A}
    if [[ -n ${NOVA_AGENT_BIN-} ]]; then
      path=("${(@)path:#$NOVA_AGENT_BIN}")
      unset NOVA_AGENT_BIN
    fi
    while [[ $dir != / && ! -e $dir/.git ]]; do dir=${dir:h}; done
    if [[ -e $dir/.git ]] && "$_nova_agent_dir/nova" routing status --quiet; then
      export NOVA_AGENT_BIN=$_nova_agent_dir/bin
      path=("$NOVA_AGENT_BIN" "${path[@]}")
    fi
  }
  typeset -ga chpwd_functions
  chpwd_functions=("${(@)chpwd_functions:#_nova_agent_path}" _nova_agent_path)
  _nova_agent_path
fi

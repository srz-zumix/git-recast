_git-recast() {
    local -a candidates
    case $CURRENT in
        2)
            if compset -P '*...' || compset -P '*..'; then
                candidates=(HEAD)
            else
                candidates=(restore completion HEAD --help)
            fi
            candidates+=("${(@f)$(git for-each-ref --format='%(refname:lstrip=2)' refs/heads refs/tags refs/remotes 2>/dev/null)}")
            compadd -a candidates
            ;;
        3)
            if [[ $words[2] == completion ]]; then
                compadd - bash zsh --
            else
                compadd - --
            fi
            ;;
    esac
}

compdef _git-recast git-recast

_git_recast_complete() {
    local cur=$1 previous=$2 position=$3 candidate prefix=
    local -a candidates=()
    COMPREPLY=()
    case "$position:$previous" in
        1:*)
            case "$cur" in
                *...*) prefix=${cur%...*}... ;;
                *..*)  prefix=${cur%..*}.. ;;
            esac
            if [[ -z $prefix ]]; then
                candidates=(restore completion HEAD --help)
            else
                candidates=(HEAD)
            fi
            while IFS= read -r candidate; do
                candidates+=("$candidate")
            done < <(git for-each-ref --format='%(refname:lstrip=2)' refs/heads refs/tags refs/remotes 2>/dev/null)
            ;;
        2:completion) candidates=(bash zsh --) ;;
        2:*) candidates=(--) ;;
        *) return 0 ;;
    esac
    for candidate in "${candidates[@]}"; do
        candidate=$prefix$candidate
        if [[ $candidate == "$cur"* ]]; then
            COMPREPLY+=("$candidate")
        fi
    done
}

# Git's Bash completion calls this for the external "recast" subcommand.
_git_recast() {
    local i
    for ((i = 1; i < cword; i++)); do
        if [[ ${words[i]} == recast ]]; then
            _git_recast_complete "$cur" "$prev" "$((cword - i))"
            return
        fi
    done
}

_git_recast_standalone() {
    _git_recast_complete "${COMP_WORDS[COMP_CWORD]}" "${COMP_WORDS[COMP_CWORD-1]}" "$COMP_CWORD"
}

complete -F _git_recast_standalone git-recast
